package teams

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/LedLimon/quizzy/backend/internal/delivery"
)

var ErrChatConflict = errors.New("conflicting Telegram chat migration")

// ChatMigrated invalidates both successful and rejected setup checks. The
// inbox can prepare a fresh check for NewID after releasing the transaction.
type ChatMigrated struct{ NewID int64 }

func (*ChatMigrated) Error() string { return "Telegram chat migrated" }
func (*ChatMigrated) Unwrap() error { return ErrNotFound }

// The origin also identifies a change of binding at the destination: a
// pre-migration check there must not authorize recovery on the original team.
func chatOrigin(ctx context.Context, db interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, chatID int64) (int64, error) {
	var pending, conflict bool
	var origin, destination int64
	err := db.QueryRow(ctx, `
		SELECT EXISTS (SELECT FROM telegram_pending_migration WHERE $1 IN (old_chat_id,new_chat_id)),
			EXISTS (SELECT FROM telegram_chat_conflict WHERE $1 IN (old_chat_id,new_chat_id)),
			coalesce((SELECT old_chat_id FROM telegram_chat_migration WHERE new_chat_id=$1),0),
			coalesce((SELECT new_chat_id FROM telegram_chat_migration WHERE old_chat_id=$1),0)`,
		chatID).Scan(&pending, &conflict, &origin, &destination)
	if err != nil {
		return 0, err
	}
	if conflict {
		return 0, ErrChatConflict
	}
	if pending {
		return 0, ErrUnavailable
	}
	if destination != 0 {
		return 0, &ChatMigrated{NewID: destination}
	}
	return origin, nil
}

// LockChat serializes a setup decision with the first migration even when
// neither chat has a team yet. Read in a new statement after taking the lock.
func LockChat(ctx context.Context, tx pgx.Tx, chatID int64) error {
	_, err := lockChatOrigin(ctx, tx, chatID)
	return err
}

func lockChatOrigin(ctx context.Context, tx pgx.Tx, chatID int64) (int64, error) {
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", chatID); err != nil {
		return 0, err
	}
	return chatOrigin(ctx, tx, chatID)
}

func (p SetupPlan) lockChat(ctx context.Context, tx pgx.Tx) error {
	origin, err := lockChatOrigin(ctx, tx, p.chatID)
	if err == nil && origin != p.origin {
		return ErrUnavailable
	}
	return err
}

// LockMigration orders the inbox reservation and the move itself against
// setup and hint claims on either endpoint, even before a team exists.
func LockMigration(ctx context.Context, tx pgx.Tx, oldID, newID int64) error {
	for _, id := range []int64{min(oldID, newID), max(oldID, newID)} {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", id); err != nil {
			return err
		}
	}
	return nil
}

// MigrateChat accepts either half of Telegram's group -> supergroup event.
// Never merge teams or link a chat already bound to another migration.
func MigrateChat(ctx context.Context, tx pgx.Tx, oldID, newID int64) error {
	if oldID >= 0 || newID >= 0 || oldID == newID {
		return ErrNotFound
	}
	if err := LockMigration(ctx, tx, oldID, newID); err != nil {
		return err
	}
	var conflict bool
	err := tx.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT FROM telegram_chat_migration
			WHERE (old_chat_id IN ($1,$2) OR new_chat_id IN ($1,$2))
			  AND (old_chat_id,new_chat_id) <> ($1,$2)
		) OR EXISTS (
			SELECT FROM telegram_chat_conflict
			WHERE old_chat_id IN ($1,$2) OR new_chat_id IN ($1,$2)
		)`, oldID, newID).Scan(&conflict)
	if err != nil {
		return err
	}
	if conflict {
		return ErrChatConflict
	}
	// Lock both teams before checking for any use of the new binding.
	// FOR UPDATE also excludes new foreign key references during cleanup.
	bound, err := tx.Exec(ctx, `SELECT id FROM team WHERE chat_id IN ($1,$2)
		ORDER BY chat_id FOR UPDATE`, oldID, newID)
	if err != nil {
		return err
	}
	if bound.RowsAffected() == 2 {
		if err := discardEmptySetup(ctx, tx, newID); err != nil {
			return err
		}
	}
	_, err = tx.Exec(ctx, `INSERT INTO telegram_chat_migration(old_chat_id,new_chat_id)
		VALUES ($1,$2) ON CONFLICT (old_chat_id) DO NOTHING`, oldID, newID)
	if err != nil {
		return err
	}
	// The first setup in the supergroup may have won the race. In that case
	// attach the alias to that single team without changing its identity.
	updated, err := tx.Exec(ctx, `UPDATE team SET chat_id = $2, migrated_from_chat_id = $1,
		version = version + 1, updated_at = now()
		WHERE chat_id IN ($1,$2) AND migrated_from_chat_id IS NULL`, oldID, newID)
	if err != nil {
		return err
	}
	// Promoting a bot may upgrade a basic group before the inviter clicks.
	// Keep the private message address. A new invitation at the destination wins.
	if _, err = tx.Exec(ctx, `UPDATE telegram_setup_hint SET chat_id=$2
		WHERE chat_id=$1 AND welcome_key IS NOT NULL AND status<>'FAILED'
		AND NOT EXISTS (SELECT FROM team WHERE chat_id=$2)
		AND NOT EXISTS (SELECT FROM telegram_setup_hint WHERE chat_id=$2 AND welcome_key IS NOT NULL AND status<>'FAILED')`, oldID, newID); err != nil {
		return err
	}
	if err := replayMembership(ctx, tx, oldID, newID); err != nil || updated.RowsAffected() == 0 {
		return err
	}
	// Roster writers take the game before the team. Never wait for them
	// while holding the binding lock: the inbox retries the whole migration.
	rows, err := tx.Query(ctx, `
		SELECT g.team_id,g.id FROM team t JOIN game g ON g.team_id=t.id
		WHERE t.chat_id=$1 AND t.status='ACTIVE' AND g.status='PUBLISHED'
			AND g.roster_frozen_at IS NULL AND g.starts_at>clock_timestamp()
			AND EXISTS (SELECT FROM registration r WHERE r.game_id=g.id AND r.seat_offer_id IS NOT NULL)
		ORDER BY g.id FOR UPDATE OF g NOWAIT`, newID)
	if err != nil {
		return err
	}
	type target struct{ Team, Game string }
	games, err := pgx.CollectRows(rows, pgx.RowToStructByPos[target])
	if err != nil {
		return err
	}
	for _, g := range games {
		if err := delivery.ReconcileSeatOffers(ctx, tx, g.Team, g.Game); err != nil {
			return err
		}
	}
	return nil
}

// Both chat locks are held. Consume early transitions atomically with the
// binding, and let the normal member cursor discard duplicates and old events.
func replayMembership(ctx context.Context, tx pgx.Tx, oldID, newID int64) error {
	if _, err := tx.Exec(ctx, `WITH moved AS (
		DELETE FROM telegram_unbound_bot WHERE chat_id=$1 AND NOT EXISTS (SELECT FROM team WHERE chat_id=$2) RETURNING *
	) INSERT INTO telegram_unbound_bot AS b(chat_id,event_time,update_id,can_deliver,can_send,inviter_id,membership_time,membership_update)
	SELECT $2,event_time,update_id,can_deliver,can_send,inviter_id,membership_time,membership_update FROM moved
	ON CONFLICT(chat_id) DO UPDATE SET inviter_id=excluded.inviter_id,
		membership_time=excluded.membership_time,membership_update=excluded.membership_update
	WHERE b.membership_time=0`, oldID, newID); err != nil {
		return err
	}
	var date, update int64
	var deliver, send bool
	err := tx.QueryRow(ctx, `
		WITH early AS (DELETE FROM telegram_unbound_bot WHERE chat_id IN ($1,$2)
			AND EXISTS (SELECT FROM team WHERE chat_id=$2) RETURNING *)
		SELECT event_time,update_id,can_deliver,can_send FROM early WHERE chat_id=$2`,
		oldID, newID).Scan(&date, &update, &deliver, &send)
	if err == nil {
		err = updateBotPermissions(ctx, tx, newID, date, update, deliver, send)
	}
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	type transition struct {
		User, Date, Update int64
		Joined             bool
	}
	// Neither endpoint necessarily had a team or even a user when a leave
	// arrived. Move the cursors under both locks and replay those for people
	// discovered since. Keep the others to fence the first supergroup page.
	_, err = tx.Exec(ctx, `WITH moved AS (
			DELETE FROM telegram_member_departure WHERE chat_id=$1 RETURNING *
		)
		INSERT INTO telegram_member_departure AS d
		SELECT $2,telegram_user_id,event_time,update_id FROM moved
		ON CONFLICT (chat_id,telegram_user_id) DO UPDATE
		SET event_time=excluded.event_time, update_id=excluded.update_id
		WHERE (d.event_time,d.update_id)<(excluded.event_time,excluded.update_id)`, oldID, newID)
	if err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `
		WITH early AS (
			DELETE FROM telegram_unbound_event WHERE chat_id IN ($1,$2) RETURNING *
		), departed AS (
			DELETE FROM telegram_member_departure d USING team t,team_member m,app_user u
			WHERE d.chat_id=$2 AND t.chat_id=d.chat_id AND t.id=m.team_id
				AND m.user_id=u.id AND u.telegram_user_id=d.telegram_user_id
			RETURNING d.telegram_user_id,d.event_time,d.update_id
		)
		SELECT u.telegram_user_id,e.event_time,e.update_id,e.joined
		FROM early e JOIN app_user u ON u.id=e.user_id
		JOIN team_member m ON m.user_id=e.user_id JOIN team t ON t.id=m.team_id
		WHERE t.chat_id=$2
		UNION ALL SELECT telegram_user_id,event_time,update_id,false FROM departed
		ORDER BY event_time,update_id`, oldID, newID)
	if err != nil {
		return err
	}
	events, err := pgx.CollectRows(rows, pgx.RowToStructByPos[transition])
	if err != nil {
		return err
	}
	for _, event := range events {
		if err := MembershipChange(ctx, tx, newID, event.User, event.Date, event.Update, event.Joined); err != nil {
			return err
		}
	}
	return nil
}

// Only undo the exact artifacts of a first /setup. Never transfer its grant
// to the original team or discard a team that has already been used.
func discardEmptySetup(ctx context.Context, tx pgx.Tx, chatID int64) error {
	err := pgx.BeginFunc(ctx, tx, func(sub pgx.Tx) error {
		var team, member string
		err := sub.QueryRow(ctx, `
			SELECT t.id,m.id FROM team t
			JOIN team_member m ON m.team_id=t.id
			WHERE t.chat_id=$1 AND t.migrated_from_chat_id IS NULL
			  AND t.status='ACTIVE' AND t.version=1 AND t.schedule_revision=0
			  AND t.bot_can_deliver AND t.bot_can_send
			  AND m.active AND m.role='ADMIN' AND m.version=1 AND m.member_event_at IS NULL
			  AND m.created_at=t.created_at AND m.role_granted_at=m.joined_at AND t.bot_checked_at IS NOT NULL
			  AND NOT EXISTS (SELECT FROM app_session WHERE suggested_team_id=t.id)
			FOR UPDATE OF m`, chatID).Scan(&team, &member)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrChatConflict
		}
		if err != nil {
			return err
		}
		// An automatic snapshot is also a setup artifact. A login, role
		// change, registration or any other reference still vetoes cleanup.
		if _, err := sub.Exec(ctx, `DELETE FROM team_member WHERE team_id=$1
			AND discovered AND role='PLAYER' AND version=1 AND member_event_at IS NULL`, team); err != nil {
			return err
		}
		if _, err := sub.Exec(ctx, "DELETE FROM team_member WHERE id=$1", member); err != nil {
			return err
		}
		_, err = sub.Exec(ctx, "DELETE FROM team WHERE id=$1", team)
		return err
	})
	// Any additional member, delivery, game, settings, audit or other team
	// reference vetoes deletion. The savepoint restores both rows.
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23503" {
		return ErrChatConflict
	}
	return err
}

// BlockChatConflict runs under the locks held by MigrateChat. Commit the
// disputed pair and pause access and delivery together with inbox completion.
func BlockChatConflict(ctx context.Context, tx pgx.Tx, oldID, newID int64) error {
	_, err := tx.Exec(ctx, `INSERT INTO telegram_chat_conflict(old_chat_id,new_chat_id)
		VALUES ($1,$2) ON CONFLICT DO NOTHING`, oldID, newID)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
		UPDATE team SET status='CHAT_CONFLICT', bot_can_deliver=false, bot_can_send=false,
			version=version+1, updated_at=now()
		WHERE status='ACTIVE' AND (chat_id IN ($1,$2) OR migrated_from_chat_id IN ($1,$2))`, oldID, newID)
	return err
}
