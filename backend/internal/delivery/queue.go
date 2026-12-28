// Package delivery stores outgoing work in the same transaction as its cause.
package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// DedupeKey identifies a logical event globally, including across restarts.
// Payload holds event details (e.g. revision and reason), not a rendered post.
type Job struct {
	TeamID    string
	GameID    *string
	Kind      string
	DedupeKey string
	Payload   json.RawMessage
	RunAt     time.Time // zero means immediately

	// Filled at claim time. A known pin must be edited in place.
	ChatID       int64
	PinMessageID int64
}

type Enqueuer interface {
	Enqueue(context.Context, pgx.Tx, Job) error
}

type Queue struct{}

func (Queue) Enqueue(ctx context.Context, tx pgx.Tx, job Job) error {
	var runAt *time.Time
	if !job.RunAt.IsZero() {
		runAt = &job.RunAt
	}
	tag, err := tx.Exec(ctx, `
		INSERT INTO delivery_job (team_id, game_id, kind, dedupe_key, payload, run_at)
		VALUES ($1, $2, $3, $4, $5, COALESCE($6, now()))
		ON CONFLICT (dedupe_key) DO NOTHING`,
		job.TeamID, job.GameID, job.Kind, job.DedupeKey, job.Payload, runAt)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 1 {
		if job.Kind == "REFRESH_PIN" {
			return supersedePins(ctx, tx, job.TeamID)
		}
		return nil
	}

	// A replay must never reset a completed or uncertain delivery. Reject a
	// colliding key instead of silently losing another team's event.
	var same bool
	err = tx.QueryRow(ctx, `
		SELECT EXISTS (SELECT FROM delivery_job
			WHERE dedupe_key = $1 AND team_id = $2 AND kind = $3
			  AND game_id IS NOT DISTINCT FROM $4)`,
		job.DedupeKey, job.TeamID, job.Kind, job.GameID).Scan(&same)
	if err != nil {
		return err
	}
	if !same {
		return errors.New("delivery key belongs to another event")
	}
	return nil
}

// Review identifies the exact UNKNOWN attempt inspected by an operator.
// A stale decision must not affect a subsequent attempt.
type Review struct {
	TeamID  string
	JobID   string
	Attempt int
}

var ErrStaleReview = errors.New("unknown delivery no longer matches review")

// Retry authorizes another send only after checking the chat for duplicates.
func (r Review) Retry(ctx context.Context, tx pgx.Tx) error {
	return r.resolve(ctx, tx, "PENDING", nil)
}

// Confirm records the message found in Telegram without sending it again.
func (r Review) Confirm(ctx context.Context, tx pgx.Tx, messageID int64) error {
	if messageID <= 0 {
		return errors.New("expected a positive message ID")
	}
	return r.resolve(ctx, tx, "SENT", &messageID)
}

func (r Review) resolve(ctx context.Context, tx pgx.Tx, status string, messageID *int64) error {
	var kind string
	err := tx.QueryRow(ctx, `
		UPDATE delivery_job SET status = $4, message_id = $5, last_error = NULL, updated_at = now(),
			pin_absent_at = CASE WHEN kind = 'REFRESH_PIN' AND $4 = 'PENDING' THEN now() END,
			run_at = CASE WHEN $4 = 'PENDING' THEN now() ELSE run_at END
		WHERE team_id = $1 AND id = $2 AND attempts = $3 AND status = 'UNKNOWN'
		RETURNING kind`, r.TeamID, r.JobID, r.Attempt, status, messageID).Scan(&kind)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrStaleReview
	}
	if err == nil && kind == "REFRESH_PIN" {
		return supersedePins(ctx, tx, r.TeamID)
	}
	return err
}
