package teams

import (
	"context"
	"errors"
	"strings"
	"time"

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
	var admin Membership
	var origin int64
	var targets []memberRef
	verified := make(map[string]time.Time)
	check := errors.New("check role recipients")
	batch := operation == "setCaptains"
	run := func() (T, error) {
		return changeCommand(ctx, m, teamID, ChangeRoles, operation, cmd, func(tx pgx.Tx, actor Membership, input fields) (T, error) {
			edits, err := parse(input)
			if err != nil {
				return zero, err
			}
			currentOrigin, err := chatOrigin(ctx, tx, actor.chatID)
			if err != nil {
				return zero, ErrUnavailable
			}
			if admin.MemberID == "" {
				targets, err = roleRecipients(ctx, tx, actor.TeamID, edits, batch)
				if err != nil {
					return zero, err
				}
				if len(targets) > 0 {
					admin, origin = actor, currentOrigin
					return zero, check
				}
			} else if !actor.VerifiedForChat(admin.chatID) || origin != currentOrigin ||
				admin.MemberID != actor.MemberID || admin.version != actor.version {
				return zero, ErrVersion
			} else if err := checkPendingMembership(ctx, tx, actor, origin, targets); err != nil {
				return zero, err
			}
			items := make([]Member, 0, len(edits))
			for _, e := range edits {
				member, err := m.setRole(ctx, tx, actor.TeamID, e, batch, verified[strings.ToLower(e.id)])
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
		present, err := m.Access.Members.IsMember(ctx, admin.chatID, target.TelegramID)
		if err != nil {
			return zero, ErrUnavailable
		}
		if !present {
			// A definitive departure is independent of the rejected role command.
			err := membershipTransaction(ctx, m.Access.Pool, func(tx pgx.Tx) error {
				return deactivateMember(ctx, tx, admin.chatID, target.ID, target.Version, checked, true)
			})
			if err != nil {
				return zero, err
			}
			return zero, ErrVersion
		}
		verified[target.ID] = checked
	}
	return run()
}

// A webhook accepted during getChatMember may not have advanced the member
// version yet. Only events for the approver or a recipient block a grant.
func checkPendingMembership(ctx context.Context, tx pgx.Tx, admin Membership, origin int64, targets []memberRef) error {
	ids := []string{admin.MemberID}
	for _, target := range targets {
		ids = append(ids, target.ID)
	}
	var pending bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (
		SELECT FROM telegram_inbox i
		JOIN app_user u ON u.telegram_user_id=(i.payload->>'UserID')::bigint
		JOIN team_member m ON m.user_id=u.id
		WHERE i.kind IN ('join','depart') AND i.status<>'DONE'
			AND (i.payload->>'ChatID') IN ($1::bigint::text,$2::bigint::text)
			AND m.team_id=$3 AND m.id=ANY($4::uuid[]))`,
		admin.chatID, origin, admin.TeamID, ids).Scan(&pending)
	if err != nil {
		return err
	}
	if pending {
		return ErrVersion
	}
	return nil
}

func roleRecipients(ctx context.Context, tx pgx.Tx, teamID string, edits []roleChange, batch bool) ([]memberRef, error) {
	var targets []memberRef
	for _, e := range edits {
		if e.role == "PLAYER" {
			continue
		}
		var target memberRef
		var role string
		err := tx.QueryRow(ctx, `SELECT m.id,u.telegram_user_id,m.version,m.role
			FROM team_member m JOIN app_user u ON u.id=m.user_id
			WHERE m.team_id=$1 AND m.id=$2 AND m.active`, teamID, e.id).
			Scan(&target.ID, &target.TelegramID, &target.Version, &role)
		if batch && errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrVersion
		}
		if err != nil {
			return nil, lookupError(err)
		}
		if target.Version != e.version || batch && role == "ADMIN" {
			return nil, ErrVersion
		}
		if role != e.role {
			targets = append(targets, target)
		}
	}
	return targets, nil
}

func (m Manager) setRole(ctx context.Context, tx pgx.Tx, teamID string, edit roleChange, captainsOnly bool, verified time.Time) (Member, error) {
	memberID, role, version := edit.id, edit.role, edit.version
	var target Member
	err := tx.QueryRow(ctx, `
			SELECT id, display_name, role, version FROM team_member
			WHERE team_id = $1 AND id = $2 AND active FOR UPDATE`, teamID, memberID).
		Scan(&target.MemberID, &target.DisplayName, &target.Role, &target.Version)
	if (captainsOnly || !verified.IsZero()) && errors.Is(err, pgx.ErrNoRows) {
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
	if role != "PLAYER" && verified.IsZero() {
		return Member{}, ErrVersion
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
	// Date authority at the observation, not the end of a long batch.
	// A delayed exit after that check must still revoke the grant.
	before := target.Role
	err = tx.QueryRow(ctx, `
			UPDATE team_member SET role = $3, version = version + 1, updated_at = now(),
				role_granted_at = CASE WHEN $3 <> 'PLAYER' THEN $4::timestamptz END,
				verified_at = greatest(verified_at, $4)
			WHERE team_id = $1 AND id = $2 RETURNING role, version`,
		teamID, memberID, role, verified).Scan(&target.Role, &target.Version)
	if err != nil {
		return Member{}, err
	}
	return target, m.audit(ctx, tx, teamID, "ROLE_CHANGED", "team_member", target.MemberID,
		map[string]any{"previousRole": before, "role": role, "version": target.Version})
}
