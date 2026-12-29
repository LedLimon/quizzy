// Package teams checks application roles against current chat membership.
package teams

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	ErrNotFound     = errors.New("resource not found")
	ErrRoleRequired = errors.New("role required")
	ErrUnavailable  = errors.New("membership unavailable")
)

// A negative answer must be definitive. Missing bot rights, unexpected
// responses and network failures are errors, never evidence of departure.
type MemberChecker interface {
	IsMember(ctx context.Context, chatID, telegramUserID int64) (bool, error)
}

type Access struct {
	Pool    *pgxpool.Pool
	Members MemberChecker
	Now     func() time.Time
}

type Action int

const (
	Participate Action = iota + 1 // Read published games or register oneself.
	ManageTeam
	ChangeRoles
	Disconnect
	ManageGame
	EditResult
)

type Membership struct {
	TeamID         string `json:"teamId"`
	TeamName       string `json:"teamName"`
	TimeZone       string `json:"timeZone"`
	MemberID       string `json:"memberId"`
	DisplayName    string `json:"displayName"`
	Role           string `json:"role"`
	CanManageTeam  bool   `json:"canManageTeam"`
	CanChangeRoles bool   `json:"canChangeRoles"`
	CanDisconnect  bool   `json:"canDisconnect"`
	chatID         int64
	version        int64
}

// VerifiedForChat prevents reusing a membership check across a group migration.
func (m Membership) VerifiedForChat(chatID int64) bool {
	return m.chatID == chatID
}

func (m *Membership) setPermissions() {
	m.CanManageTeam = m.allows(ManageTeam, false)
	m.CanChangeRoles = m.allows(ChangeRoles, false)
	m.CanDisconnect = m.allows(Disconnect, false)
}

func (m Membership) allows(action Action, assigned bool) bool {
	switch action {
	case Participate:
		return true
	case ManageTeam:
		return m.Role == "CAPTAIN" || m.Role == "ADMIN"
	case ChangeRoles, Disconnect:
		return m.Role == "ADMIN"
	case ManageGame:
		return assigned || m.allows(ManageTeam, false)
	case EditResult:
		return m.CanEditResult(assigned)
	default:
		return false
	}
}

// CanEditResult requires a current game assignment or the team captain role.
func (m Membership) CanEditResult(assigned bool) bool {
	return assigned || m.Role == "CAPTAIN"
}

// A negative check can finish after a new positive check or promotion. Keep
// the return and subsequent grants, but revoke pre-gap assignments even if
// only the team role changed. A delayed older event may also have advanced
// the version. An inactive member's old check must never cross a re-login.
const deactivate = `
	UPDATE team_member m SET active = m.active AND (m.verified_at > $4 OR
			(m.version > $3 AND coalesce(m.role_granted_at >= $4, false))),
		joined_at = CASE WHEN m.verified_at > $4 THEN m.verified_at END,
		role = CASE WHEN m.version > $3 AND m.role_granted_at >= $4 THEN m.role ELSE 'PLAYER' END,
		role_granted_at = CASE WHEN m.version > $3 AND m.role_granted_at >= $4 THEN m.role_granted_at END,
		revoked_version = m.version + 1, revoked_before = greatest(m.revoked_before, $4 + interval '1 microsecond'),
		version = m.version + 1,
		verified_at = greatest(m.verified_at, $4), updated_at = now()
	FROM team t WHERE t.id = m.team_id AND t.chat_id = $1 AND t.status = 'ACTIVE'
		AND m.id = $2 AND (m.version = $3 OR
			($5::boolean AND m.active AND (m.revoked_version <= $3 OR m.revoked_before <= $4)))`

// RequireAccess takes internal team and user IDs. Never discover or create
// memberships by probing a team ID. Re-read permissions after the network call.
func (a Access) RequireAccess(ctx context.Context, teamID, actorID string, action Action) (Membership, error) {
	if !validID(teamID) || !validID(actorID) {
		return Membership{}, ErrNotFound
	}
	var chatID, telegramID, version int64
	var memberID string
	err := a.Pool.QueryRow(ctx, `
		SELECT t.chat_id, u.telegram_user_id, m.id, m.version
		FROM team_member m JOIN team t ON t.id = m.team_id JOIN app_user u ON u.id = m.user_id
		WHERE t.id = $1 AND u.id = $2 AND m.active AND t.status = 'ACTIVE'`,
		teamID, actorID).Scan(&chatID, &telegramID, &memberID, &version)
	if err != nil {
		return Membership{}, lookupError(err)
	}
	checked := a.Now()
	present, err := a.Members.IsMember(ctx, chatID, telegramID)
	if err != nil {
		return Membership{}, ErrUnavailable
	}
	if !present {
		if err := membershipTransaction(ctx, a.Pool, func(tx pgx.Tx) error {
			return deactivateMember(ctx, tx, chatID, memberID, version, checked, true)
		}); err != nil {
			return Membership{}, err
		}
		return Membership{}, ErrNotFound
	}
	m := Membership{chatID: chatID}
	err = a.Pool.QueryRow(ctx, `
		UPDATE team_member m SET verified_at = greatest(m.verified_at, $4), updated_at = now()
		FROM team t WHERE t.id = m.team_id AND t.chat_id = $1 AND t.status = 'ACTIVE'
			AND m.id = $2 AND m.active AND m.version = $3
			AND m.team_id = $5 AND m.user_id = $6
		RETURNING t.id, t.name, t.time_zone, m.id, m.display_name, m.role`,
		chatID, memberID, version, checked, teamID, actorID).Scan(
		&m.TeamID, &m.TeamName, &m.TimeZone, &m.MemberID, &m.DisplayName, &m.Role)
	if err != nil {
		return Membership{}, lookupError(err)
	}
	if !m.allows(action, false) {
		return Membership{}, ErrRoleRequired
	}
	m.setPermissions()
	return m, nil
}

func validID(id string) bool {
	return len(id) == 36 && uuid.Validate(id) == nil
}

func lookupError(err error) error {
	if errors.Is(err, pgx.ErrNoRows) || errors.Is(err, ErrNotFound) {
		return ErrNotFound
	}
	// Preserve SQLSTATE for the transaction owner. Only a failed membership
	// check should be reported as Telegram being unavailable.
	return err
}

// GameCaptain reads the current captain's team_member.id scoped to BOTH ids.
// Return ErrNotFound for a missing game and an empty ID for an unassigned one.
type GameCaptain func(ctx context.Context, teamID, gameID string) (string, error)

func (a Access) RequireGameAccess(ctx context.Context, teamID, gameID, actorID string, action Action, captain GameCaptain) (Membership, error) {
	if !validID(gameID) {
		return Membership{}, ErrNotFound
	}
	m, err := a.RequireAccess(ctx, teamID, actorID, Participate)
	if err != nil {
		return Membership{}, err
	}
	if captain == nil {
		return Membership{}, ErrUnavailable
	}
	assigned, err := captain(ctx, m.TeamID, gameID)
	if err != nil {
		return Membership{}, lookupError(err)
	}
	// An ID from the game lookup alone cannot distinguish periods of
	// membership. Recheck both the role and any post-break assignment in
	// the same snapshot, including a break during the lookup itself.
	var current bool
	err = a.Pool.QueryRow(ctx, `
		SELECT t.name, t.time_zone, m.display_name, m.role,
			m.revoked_version = 0 OR EXISTS (
				SELECT FROM game g WHERE g.team_id = m.team_id AND g.id = $5 AND current_captain(g, m)
			)
		FROM team_member m JOIN team t ON t.id = m.team_id
		WHERE t.id = $1 AND t.chat_id = $2 AND t.status = 'ACTIVE'
			AND m.id = $3 AND m.user_id = $4 AND m.active`,
		m.TeamID, m.chatID, m.MemberID, actorID, gameID).Scan(&m.TeamName, &m.TimeZone, &m.DisplayName, &m.Role, &current)
	if err != nil {
		return Membership{}, lookupError(err)
	}
	if !m.allows(action, current && assigned == m.MemberID) {
		return Membership{}, ErrRoleRequired
	}
	m.setPermissions()
	return m, nil
}

// ForUser is only for personal views. Release the query connection before
// contacting Telegram, and never return a partial profile on a transient error.
func (a Access) ForUser(ctx context.Context, actorID string) ([]Membership, error) {
	rows, err := a.Pool.Query(ctx, `
		SELECT team_id FROM team_member WHERE user_id = $1 AND active ORDER BY team_id`, actorID)
	if err != nil {
		return nil, ErrUnavailable
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, ErrUnavailable
	}
	list := make([]Membership, 0, len(ids))
	for _, id := range ids {
		m, err := a.RequireAccess(ctx, id, actorID, Participate)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		list = append(list, m)
	}
	if len(ids) <= 1 {
		return list, nil
	}
	return a.current(ctx, actorID, list)
}

// A check of another chat can outlive an earlier grant.
// Read the current roles in one snapshot and only for the exact bindings
// verified by this request. Never include a newly joined or migrated chat.
func (a Access) current(ctx context.Context, actorID string, verified []Membership) ([]Membership, error) {
	if len(verified) == 0 {
		return []Membership{}, nil
	}
	ids := make([]string, 0, len(verified))
	checked := make(map[string]Membership, len(verified))
	for _, m := range verified {
		ids = append(ids, m.MemberID)
		checked[m.MemberID] = m
	}
	rows, err := a.Pool.Query(ctx, `
		SELECT t.id, t.name, t.time_zone, t.chat_id, m.id, m.display_name, m.role
		FROM team_member m JOIN team t ON t.id = m.team_id
		WHERE m.user_id = $1 AND m.id = ANY($2::uuid[]) AND m.active AND t.status = 'ACTIVE'
		ORDER BY t.id`, actorID, ids)
	if err != nil {
		return nil, ErrUnavailable
	}
	defer rows.Close()
	list := make([]Membership, 0, len(verified))
	for rows.Next() {
		var m Membership
		if err := rows.Scan(&m.TeamID, &m.TeamName, &m.TimeZone, &m.chatID, &m.MemberID, &m.DisplayName, &m.Role); err != nil {
			return nil, ErrUnavailable
		}
		prior := checked[m.MemberID]
		if m.TeamID == prior.TeamID && prior.VerifiedForChat(m.chatID) {
			m.setPermissions()
			list = append(list, m)
		}
	}
	if rows.Err() != nil {
		return nil, ErrUnavailable
	}
	return list, nil
}
