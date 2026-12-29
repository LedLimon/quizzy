package teams

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Link is a verified start_param. Only a fresh login may establish a
// membership. A personal read must never silently reactivate a former member.
type Link struct {
	teamID     string
	chatID     int64
	telegramID int64
	memberID   *string
	version    int64
	wasActive  bool
	verified   time.Time
	present    bool
}

func (a Access) CheckLink(ctx context.Context, key string, telegramID int64) (Link, error) {
	if key == "" {
		return Link{}, nil
	}
	l := Link{telegramID: telegramID}
	err := a.Pool.QueryRow(ctx, `
		SELECT t.id, t.chat_id, m.id, coalesce(m.version, 0), coalesce(m.active, false)
		FROM team t LEFT JOIN app_user u ON u.telegram_user_id = $2
		LEFT JOIN team_member m ON m.user_id = u.id AND m.team_id = t.id
		WHERE t.public_key = $1 AND t.status = 'ACTIVE'`, key, telegramID).
		Scan(&l.teamID, &l.chatID, &l.memberID, &l.version, &l.wasActive)
	if errors.Is(err, pgx.ErrNoRows) {
		return Link{}, nil
	}
	if err != nil {
		return Link{}, ErrUnavailable
	}
	l.verified = a.Now()
	l.present, err = a.Members.IsMember(ctx, l.chatID, telegramID)
	if err != nil {
		return Link{}, ErrUnavailable
	}
	return l, nil
}

// Apply rechecks the chat binding inside the login transaction. A returning
// user starts as a player even if the inactive row still has an old role.
func (l Link) Apply(ctx context.Context, tx pgx.Tx) (*string, error) {
	if !l.present {
		if l.memberID != nil {
			if err := membershipTransaction(ctx, tx, func(sub pgx.Tx) error {
				return deactivateMember(ctx, sub, l.chatID, *l.memberID, l.version, l.verified, l.wasActive)
			}); err != nil {
				return nil, ErrUnavailable
			}
		} else if l.teamID != "" {
			if _, err := advanceUnbound(ctx, tx, l.chatID); err != nil {
				return nil, ErrUnavailable
			}
		}
		return nil, nil
	}
	tag, err := tx.Exec(ctx, `
		INSERT INTO team_member AS m (team_id, user_id, display_name, verified_at, joined_at)
		SELECT t.id, u.id, u.name, $4, $4 FROM team t CROSS JOIN app_user u
		WHERE t.id = $1 AND t.chat_id = $2 AND t.status = 'ACTIVE' AND u.telegram_user_id = $3
		ON CONFLICT (team_id, user_id) DO UPDATE
		SET active = true, discovered = false, verified_at = greatest(m.verified_at, $4), updated_at = now(),
			joined_at = CASE WHEN m.active THEN m.joined_at ELSE $4 END,
			revoked_version = CASE WHEN m.active THEN m.revoked_version ELSE m.version + 1 END,
			role_granted_at = CASE WHEN m.active THEN m.role_granted_at END,
			role = CASE WHEN m.active THEN m.role ELSE 'PLAYER' END,
			version = CASE WHEN m.active THEN m.version ELSE m.version + 1 END
		WHERE m.version = $5 OR ($5 = 0 AND m.discovered AND m.active AND m.revoked_version = 0)`,
		l.teamID, l.chatID, l.telegramID, l.verified, l.version)
	if err != nil {
		return nil, ErrUnavailable
	}
	if tag.RowsAffected() == 0 {
		return nil, nil
	}
	return &l.teamID, nil
}
