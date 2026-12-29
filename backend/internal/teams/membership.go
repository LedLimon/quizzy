package teams

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/LedLimon/quizzy/backend/internal/roster/queue"
)

type setupCandidate struct {
	memberID *string
	version  int64
}

func readCandidate(ctx context.Context, db interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, chatID, actorID int64) (setupCandidate, error) {
	var c setupCandidate
	err := db.QueryRow(ctx, `
		SELECT m.id, coalesce(m.version, r.revision, 0)
		FROM (SELECT $1::bigint AS chat_id) c
		LEFT JOIN telegram_unbound_membership r USING (chat_id)
		LEFT JOIN team t USING (chat_id)
		LEFT JOIN app_user u ON u.telegram_user_id = $2
		LEFT JOIN team_member m ON m.team_id = t.id AND m.user_id = u.id`,
		chatID, actorID).Scan(&c.memberID, &c.version)
	return c, err
}

func advanceUnbound(ctx context.Context, tx pgx.Tx, chatID int64) (int64, error) {
	var revision int64
	err := tx.QueryRow(ctx, `
		INSERT INTO telegram_unbound_membership AS r(chat_id, revision) VALUES ($1, 1)
		ON CONFLICT (chat_id) DO UPDATE SET revision = r.revision + 1
		RETURNING revision`, chatID).Scan(&revision)
	return revision, err
}

// Both a standalone check and a login/inbox transaction can discover a
// departure. Roll back to a savepoint (or release the whole transaction)
// before waiting for a competing roster writer to release the game.
func membershipTransaction(ctx context.Context, db interface {
	Begin(context.Context) (pgx.Tx, error)
}, apply func(pgx.Tx) error) error {
	for attempt := 0; ; attempt++ {
		err := pgx.BeginFunc(ctx, db, apply)
		var busy *pgconn.PgError
		if attempt >= 40 || !errors.As(err, &busy) || busy.Code != "55P03" {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(25 * time.Millisecond):
		}
	}
}

func deactivateMember(ctx context.Context, tx pgx.Tx, chatID int64, memberID string, version int64, checked time.Time, wasActive bool) error {
	tag, err := tx.Exec(ctx, deactivate, chatID, memberID, version, checked, wasActive)
	if err != nil || tag.RowsAffected() == 0 {
		return err
	}
	return queue.Depart(ctx, tx, memberID, checked.Add(time.Microsecond))
}

// A return also proves a departure, even if "left" arrives later.
func MembershipChange(ctx context.Context, tx pgx.Tx, chatID, userID, date, updateID int64, joined bool) error {
	return membershipTransaction(ctx, tx, func(sub pgx.Tx) error {
		return membershipChange(ctx, sub, chatID, userID, date, updateID, joined, "")
	})
}

// A named chat_member join can establish membership before a first login.
// Historical transitions replayed on migration only revoke old authority.
func MemberJoined(ctx context.Context, tx pgx.Tx, chatID, date, updateID int64, user Participant) error {
	return membershipTransaction(ctx, tx, func(sub pgx.Tx) error {
		return membershipChange(ctx, sub, chatID, user.ID, date, updateID, true, user.Name)
	})
}

func membershipChange(ctx context.Context, tx pgx.Tx, chatID, userID, date, updateID int64, joined bool, name string) error {
	// Serialize with first setup, which may not have inserted a member yet.
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", chatID); err != nil {
		return err
	}
	var memberID string
	var previous, revokedBefore *time.Time
	var previousID *int64
	var previousJoin *bool
	err := tx.QueryRow(ctx, `
		SELECT m.id, m.member_event_at, m.member_update_id, m.member_event_joined, m.revoked_before
		FROM team_member m JOIN team t ON t.id = m.team_id JOIN app_user u ON u.id = m.user_id
		WHERE (t.chat_id = $1 OR t.migrated_from_chat_id = $1) AND u.telegram_user_id = $2
		FOR UPDATE OF m`, chatID, userID).Scan(&memberID, &previous, &previousID, &previousJoin, &revokedBefore)
	if errors.Is(err, pgx.ErrNoRows) {
		if _, err = advanceUnbound(ctx, tx, chatID); err != nil {
			return err
		}
		if err := unrecognizedMember(ctx, tx, chatID, userID, date, updateID, joined, name); err != nil {
			return err
		}
		// In the interval before the migration message, a supergroup can
		// already report a break for a member of its original team.
		_, err = tx.Exec(ctx, `
			INSERT INTO telegram_unbound_event AS e(chat_id,user_id,event_time,update_id,joined)
			SELECT $1,u.id,$3,$4,$5 FROM app_user u WHERE u.telegram_user_id=$2
				AND EXISTS (SELECT FROM team_member m WHERE m.user_id=u.id)
				AND NOT EXISTS (SELECT FROM telegram_chat_migration WHERE $1 IN (old_chat_id,new_chat_id))
			ON CONFLICT (chat_id,user_id) DO UPDATE SET event_time=excluded.event_time,
				update_id=excluded.update_id, joined=excluded.joined
			WHERE (e.event_time,e.update_id) < (excluded.event_time,excluded.update_id)`,
			chatID, userID, date, updateID, joined)
		return err
	}
	if err != nil {
		return err
	}
	at := time.Unix(date, 0)
	if previous != nil && (previous.After(at) || previous.Equal(at) && previousID != nil && *previousID >= updateID) {
		return nil
	}
	_, err = tx.Exec(ctx, `
		UPDATE team_member SET member_event_at = $2, member_update_id = $3, member_event_joined = $4,
			version = version + 1, updated_at = now() WHERE id = $1`, memberID, at, updateID, joined)
	if err != nil {
		return err
	}

	// Telegram cannot order a grant relative to an unseen break within one
	// second. Consecutive leave/join updates describe the same break. With
	// a gap in update IDs we may instead have overtaken a second departure.
	cutoff := at.Add(time.Second)
	paired := joined && previous != nil && previous.Equal(at) && previousJoin != nil && !*previousJoin &&
		previousID != nil && *previousID == updateID-1
	if revokedBefore != nil && revokedBefore.After(cutoff) {
		return nil
	}
	if joined && name != "" {
		// A later negative membership check wins over a delayed re-entry.
		// Never reactivate on the alias of a retired group.
		// If "left" was missed the row may still be active. Record the
		// positive observation before revoking pre-break grants below.
		_, err = tx.Exec(ctx, `UPDATE team_member m SET active=true,
			role=CASE WHEN m.active THEN m.role ELSE 'PLAYER' END,
			role_granted_at=CASE WHEN m.active THEN m.role_granted_at END,
			joined_at=$2, verified_at=greatest(m.verified_at,$2),
			revoked_version=CASE WHEN m.active THEN m.revoked_version ELSE m.version END
			FROM team t WHERE t.id=m.team_id AND t.chat_id=$3 AND t.status='ACTIVE'
			AND m.id=$1 AND (m.verified_at<$2 OR (NOT m.active AND
				(m.verified_at=$2 OR m.revoked_before=$4)))`, memberID, at, chatID, cutoff)
		if err != nil {
			return err
		}
	}
	if paired {
		return nil
	}
	presence := cutoff
	if joined {
		presence = at
	}
	_, err = tx.Exec(ctx, `
		UPDATE team_member SET revoked_version = version, revoked_before = $2,
			active = active AND (verified_at >= $3 OR coalesce(role_granted_at >= $2, false)),
			joined_at = CASE WHEN active AND verified_at >= $3 THEN verified_at END,
			role = CASE WHEN role_granted_at >= $2 THEN role ELSE 'PLAYER' END,
			role_granted_at = CASE WHEN role_granted_at >= $2 THEN role_granted_at END
		WHERE id = $1`, memberID, cutoff, presence)
	if err != nil {
		return err
	}
	// A confirmed join preserves a signup accepted in the same second.
	// Keep the conservative one-second boundary for grants of authority.
	return queue.Depart(ctx, tx, memberID, presence)
}
