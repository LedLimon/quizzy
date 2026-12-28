package teams

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

var ErrChatConflict = errors.New("conflicting Telegram chat migration")

// ChatMigrated invalidates both successful and rejected setup checks. The
// inbox can prepare a fresh check for NewID after releasing the transaction.
type ChatMigrated struct{ NewID int64 }

func (*ChatMigrated) Error() string { return "Telegram chat migrated" }
func (*ChatMigrated) Unwrap() error { return ErrNotFound }

func checkMigration(ctx context.Context, db interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, chatID int64) error {
	var moved ChatMigrated
	err := db.QueryRow(ctx, "SELECT new_chat_id FROM telegram_chat_migration WHERE old_chat_id=$1", chatID).Scan(&moved.NewID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return &moved
}

// LockChat serializes a setup decision with the first migration even when
// neither chat has a team yet. Read in a new statement after taking the lock.
func LockChat(ctx context.Context, tx pgx.Tx, chatID int64) error {
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", chatID); err != nil {
		return err
	}
	return checkMigration(ctx, tx, chatID)
}

// MigrateChat accepts either half of Telegram's group -> supergroup event.
// Never merge teams or link a chat already bound to another migration.
func MigrateChat(ctx context.Context, tx pgx.Tx, oldID, newID int64) error {
	if oldID >= 0 || newID >= 0 || oldID == newID {
		return ErrNotFound
	}
	for _, id := range []int64{min(oldID, newID), max(oldID, newID)} {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", id); err != nil {
			return err
		}
	}
	var conflict bool
	err := tx.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT FROM telegram_chat_migration
			WHERE (old_chat_id IN ($1,$2) OR new_chat_id IN ($1,$2))
			  AND (old_chat_id,new_chat_id) <> ($1,$2)
		) OR (SELECT count(*) FROM team WHERE chat_id IN ($1,$2)) > 1`, oldID, newID).Scan(&conflict)
	if err != nil {
		return err
	}
	if conflict {
		return ErrChatConflict
	}
	_, err = tx.Exec(ctx, `INSERT INTO telegram_chat_migration(old_chat_id,new_chat_id)
		VALUES ($1,$2) ON CONFLICT (old_chat_id) DO NOTHING`, oldID, newID)
	if err != nil {
		return err
	}
	// The first setup in the supergroup may have won the race. In that case
	// attach the alias to that single team without changing its identity.
	_, err = tx.Exec(ctx, `UPDATE team SET chat_id = $2, migrated_from_chat_id = $1,
		version = version + 1, updated_at = now()
		WHERE chat_id IN ($1,$2) AND migrated_from_chat_id IS NULL`, oldID, newID)
	return err
}
