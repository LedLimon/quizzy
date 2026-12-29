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
			WHERE team_id = $1 AND active ORDER BY display_name, id`, actor.TeamID)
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

func (m Manager) SetRole(ctx context.Context, teamID, memberID string, cmd Command) (Member, error) {
	return change(ctx, m, teamID, ChangeRoles, "setMemberRole", cmd, func(tx pgx.Tx, actor Membership, version int64, input fields) (Member, error) {
		var role string
		if version == 0 || !input.take("role", &role) || len(input) != 0 || (role != "PLAYER" && role != "CAPTAIN" && role != "ADMIN") {
			return Member{}, ErrInvalid
		}
		if !validID(memberID) {
			return Member{}, ErrNotFound
		}
		return m.setRole(ctx, tx, actor.TeamID, memberID, role, version, false)
	})
}

// SetCaptains applies only the explicitly reviewed changes. Joining the chat
// after "select all" never grants somebody rights in an outstanding request.
func (m Manager) SetCaptains(ctx context.Context, teamID string, cmd Command) ([]Member, error) {
	return changeCommand(ctx, m, teamID, ChangeRoles, "setCaptains", cmd, func(tx pgx.Tx, actor Membership, input fields) ([]Member, error) {
		var changes []fields
		if !input.take("changes", &changes) || len(changes) == 0 || len(input) != 0 {
			return nil, ErrInvalid
		}
		members := make([]Member, 0, len(changes))
		seen := make(map[string]bool)
		for _, item := range changes {
			var id, role string
			var version int64
			if !item.take("memberId", &id) || !validID(id) || seen[strings.ToLower(id)] ||
				!item.take("expectedVersion", &version) || version < 1 || version > maxVersion ||
				!item.take("role", &role) || (role != "PLAYER" && role != "CAPTAIN") || len(item) != 0 {
				return nil, ErrInvalid
			}
			seen[strings.ToLower(id)] = true
			member, err := m.setRole(ctx, tx, actor.TeamID, id, role, version, true)
			if err != nil {
				return nil, err
			}
			members = append(members, member)
		}
		return members, nil
	})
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
