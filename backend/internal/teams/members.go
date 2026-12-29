package teams

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"
)

type Member struct {
	MemberID    string `json:"memberId"`
	DisplayName string `json:"displayName"`
	Role        string `json:"role,omitempty"`
	Version     int64  `json:"version,omitempty"`
}

func (m Manager) Members(ctx context.Context, teamID, gameID string) ([]Member, error) {
	var list []Member
	err := m.withTeam(ctx, teamID, Participate, false, func(tx pgx.Tx, actor Membership) error {
		var assigned bool
		if gameID != "" {
			if !validID(gameID) {
				return ErrInvalid
			}
			// withTeam already holds the team row FOR SHARE. Captain changes
			// need that row for writing. Waiting for the game here would invert
			// the game -> team lock order used by roster changes.
			err := tx.QueryRow(ctx, `
				SELECT coalesce(current_captain(g, m), false) FROM game g
				JOIN team_member m ON m.team_id = g.team_id AND m.id = $3
				WHERE g.team_id = $1 AND g.id = $2`, actor.TeamID, gameID, actor.MemberID).Scan(&assigned)
			if err != nil {
				return lookupError(err)
			}
		}
		if !actor.allows(ManageGame, assigned) {
			return ErrRoleRequired
		}
		rows, err := tx.Query(ctx, `
			SELECT id, display_name, role, version FROM team_member
			WHERE team_id = $1 AND active AND ($2 OR NOT discovered)
			ORDER BY display_name, id`, actor.TeamID, actor.CanChangeRoles)
		if err != nil {
			return err
		}
		list, err = pgx.CollectRows(rows, pgx.RowToStructByPos[Member])
		if !actor.CanManageTeam {
			for i := range list {
				list[i].Role = ""
				list[i].Version = 0
			}
		}
		return err
	})
	return list, err
}

type roleChange struct {
	id, role string
	version  int64
}

func (m Manager) SetRole(ctx context.Context, teamID, memberID string, cmd Command) (Member, error) {
	return roleCommand(ctx, m, teamID, "setMemberRole", cmd, func(input fields) ([]roleChange, error) {
		edit := roleChange{id: memberID}
		if !input.take("expectedVersion", &edit.version) || edit.version < 1 || edit.version > maxVersion ||
			!input.take("role", &edit.role) || len(input) != 0 || (edit.role != "PLAYER" && edit.role != "CAPTAIN" && edit.role != "ADMIN") {
			return nil, ErrInvalid
		}
		if !validID(memberID) {
			return nil, ErrNotFound
		}
		return []roleChange{edit}, nil
	}, func(items []Member) Member { return items[0] })
}

// SetCaptains applies only the explicitly reviewed changes. Joining the chat
// after "select all" never grants somebody rights in an outstanding request.
func (m Manager) SetCaptains(ctx context.Context, teamID string, cmd Command) ([]Member, error) {
	return roleCommand(ctx, m, teamID, "setCaptains", cmd, func(input fields) ([]roleChange, error) {
		var changes []fields
		if !input.take("changes", &changes) || len(changes) == 0 || len(input) != 0 {
			return nil, ErrInvalid
		}
		edits := make([]roleChange, len(changes))
		seen := make(map[string]bool)
		for i, item := range changes {
			e := &edits[i]
			if !item.take("memberId", &e.id) || !validID(e.id) || seen[strings.ToLower(e.id)] ||
				!item.take("expectedVersion", &e.version) || e.version < 1 || e.version > maxVersion ||
				!item.take("role", &e.role) || (e.role != "PLAYER" && e.role != "CAPTAIN") || len(item) != 0 {
				return nil, ErrInvalid
			}
			seen[strings.ToLower(e.id)] = true
		}
		return edits, nil
	}, func(items []Member) []Member { return items })
}

// The first authorized pass resolves only this team's targets. Release all
// locks before calling Telegram. A replay returns the stored result without
// probing anyone. The committing pass rechecks the session, admin, binding
// and every expected version, including changes earlier in the batch.
func roleCommand[T any](ctx context.Context, m Manager, teamID, operation string, cmd Command,
	parse func(fields) ([]roleChange, error), result func([]Member) T) (T, error) {
	var zero T
	var chatID int64
	var targets []admin
	check := errors.New("check role recipients")
	batch := operation == "setCaptains"
	run := func() (T, error) {
		return changeCommand(ctx, m, teamID, ChangeRoles, operation, cmd, func(tx pgx.Tx, actor Membership, input fields) (T, error) {
			edits, err := parse(input)
			if err != nil {
				return zero, err
			}
			if _, err := chatOrigin(ctx, tx, actor.chatID); err != nil {
				return zero, ErrUnavailable
			}
			if chatID == 0 {
				for _, e := range edits {
					if e.role == "PLAYER" {
						continue
					}
					var target admin
					var role string
					err := tx.QueryRow(ctx, `SELECT m.id,u.telegram_user_id,m.version,m.role
						FROM team_member m JOIN app_user u ON u.id=m.user_id
						WHERE m.team_id=$1 AND m.id=$2 AND m.active`, actor.TeamID, e.id).
						Scan(&target.ID, &target.TelegramID, &target.Version, &role)
					if batch && errors.Is(err, pgx.ErrNoRows) {
						return zero, ErrVersion
					}
					if err != nil {
						return zero, lookupError(err)
					}
					if target.Version != e.version || batch && role == "ADMIN" {
						return zero, ErrVersion
					}
					if role != e.role {
						targets = append(targets, target)
					}
				}
				if len(targets) > 0 {
					chatID = actor.chatID
					return zero, check
				}
			} else if !actor.VerifiedForChat(chatID) {
				return zero, ErrVersion
			}
			items := make([]Member, 0, len(edits))
			for _, e := range edits {
				member, err := m.setRole(ctx, tx, actor.TeamID, e.id, e.role, e.version, batch)
				if err != nil {
					return zero, err
				}
				items = append(items, member)
			}
			return result(items), nil
		})
	}
	value, err := run()
	if !errors.Is(err, check) {
		return value, err
	}
	for _, target := range targets {
		checked := m.Access.Now()
		present, err := m.Access.Members.IsMember(ctx, chatID, target.TelegramID)
		if err != nil {
			return zero, ErrUnavailable
		}
		if !present {
			// A definitive departure is independent of the rejected role command.
			err := membershipTransaction(ctx, m.Access.Pool, func(tx pgx.Tx) error {
				return deactivateMember(ctx, tx, chatID, target.ID, target.Version, checked, true)
			})
			if err != nil {
				return zero, err
			}
			return zero, ErrVersion
		}
	}
	return run()
}

func (m Manager) setRole(ctx context.Context, tx pgx.Tx, teamID, memberID, role string, version int64, captainsOnly bool) (Member, error) {
	var target Member
	err := tx.QueryRow(ctx, `
			SELECT id, display_name, role, version FROM team_member
			WHERE team_id = $1 AND id = $2 AND active FOR UPDATE`, teamID, memberID).
		Scan(&target.MemberID, &target.DisplayName, &target.Role, &target.Version)
	if captainsOnly && errors.Is(err, pgx.ErrNoRows) {
		return Member{}, ErrVersion
	}
	if err != nil {
		return Member{}, lookupError(err)
	}
	if version != target.Version || (captainsOnly && target.Role == "ADMIN") {
		return Member{}, ErrVersion
	}
	if target.Role == role {
		return target, nil
	}
	if target.Role == "ADMIN" {
		// A concurrent Telegram departure can also deactivate the other admin.
		var other string
		err = tx.QueryRow(ctx, `
				SELECT id FROM team_member
				WHERE team_id = $1 AND active AND role = 'ADMIN' AND id <> $2
				ORDER BY id LIMIT 1 FOR SHARE`, teamID, memberID).Scan(&other)
		if errors.Is(err, pgx.ErrNoRows) {
			return Member{}, ErrLastAdmin
		}
		if err != nil {
			return Member{}, err
		}
	}
	before := target.Role
	err = tx.QueryRow(ctx, `
			UPDATE team_member SET role = $3, version = version + 1, updated_at = now(),
				role_granted_at = CASE WHEN $3 <> 'PLAYER' THEN $4::timestamptz END
			WHERE team_id = $1 AND id = $2 RETURNING role, version`,
		teamID, memberID, role, m.Access.Now()).Scan(&target.Role, &target.Version)
	if err != nil {
		return Member{}, err
	}
	return target, m.audit(ctx, tx, teamID, "ROLE_CHANGED", "team_member", target.MemberID,
		map[string]any{"previousRole": before, "role": role, "version": target.Version})
}
