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
	TeamID        string
	GameID        *string
	PublicationID *string
	Kind          string
	DedupeKey     string
	Payload       json.RawMessage
	RunAt         time.Time // zero means immediately

	// Filled at claim time. A known message must be edited in place.
	ChatID       int64
	PinMessageID int64
	PinHash      []byte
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
	if job.Kind == "REFRESH_PIN" && job.GameID != nil && job.PublicationID == nil {
		if err := tx.QueryRow(ctx, "SELECT publication_id FROM game WHERE team_id=$1 AND id=$2",
			job.TeamID, job.GameID).Scan(&job.PublicationID); err != nil {
			return err
		}
	}
	tag, err := tx.Exec(ctx, `
		INSERT INTO delivery_job (team_id, game_id, kind, dedupe_key, payload, run_at, publication_id)
		VALUES ($1, $2, $3, $4, $5, COALESCE($6, now()), $7)
		ON CONFLICT (dedupe_key) DO NOTHING`,
		job.TeamID, job.GameID, job.Kind, job.DedupeKey, job.Payload, runAt, job.PublicationID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 1 {
		if job.Kind == "REFRESH_PIN" {
			if job.PublicationID != nil {
				// Revisions for game changes are allocated under the team lock.
				// Repairs reuse this publication's revision, even after newer batches.
				if _, err := tx.Exec(ctx, `UPDATE publication SET revision=($3::jsonb->>'revision')::bigint
					WHERE team_id=$1 AND id=$2 AND revision<($3::jsonb->>'revision')::bigint`,
					job.TeamID, job.PublicationID, job.Payload); err != nil {
					return err
				}
			}
			return supersedePins(ctx, tx, job.TeamID, job.PublicationID)
		}
		return nil
	}

	// A replay must never reset a completed or uncertain delivery. Reject a
	// colliding key instead of silently losing another team's event.
	var same bool
	err = tx.QueryRow(ctx, `
		SELECT EXISTS (SELECT FROM delivery_job
			WHERE dedupe_key = $1 AND team_id = $2 AND kind = $3
			  AND game_id IS NOT DISTINCT FROM $4 AND publication_id IS NOT DISTINCT FROM $5)`,
		job.DedupeKey, job.TeamID, job.Kind, job.GameID, job.PublicationID).Scan(&same)
	if err != nil {
		return err
	}
	if !same {
		return errors.New("delivery key belongs to another event")
	}
	return nil
}

// Review identifies the exact UNKNOWN attempt inspected by an operator.
// For pins, JobID is the opaque value returned by ReadPin in this chat.
// A stale decision must not affect a subsequent attempt.
type Review struct {
	TeamID        string
	PublicationID *string
	JobID         string
	Attempt       int
	// Required for a private destination and after a group move.
	CheckedChatID int64
}

var ErrStaleReview = errors.New("unknown delivery no longer matches review")

// Retry authorizes another send only after checking the chat for duplicates.
func (r Review) Retry(ctx context.Context, tx pgx.Tx) error {
	return r.resolve(ctx, tx, nil)
}

// Confirm records the message found in Telegram. A pin still needs a
// successful in-place update and confirmation before it counts as delivered.
func (r Review) Confirm(ctx context.Context, tx pgx.Tx, messageID int64) error {
	if messageID <= 0 {
		return errors.New("expected a positive message ID")
	}
	return r.resolve(ctx, tx, &messageID)
}

func (r Review) resolve(ctx context.Context, tx pgx.Tx, messageID *int64) error {
	// Serialize the check and decision with migration and revision changes.
	var chatID int64
	var moved bool
	err := tx.QueryRow(ctx, `SELECT chat_id, migrated_from_chat_id IS NOT NULL
		FROM team WHERE id=$1 FOR NO KEY UPDATE`, r.TeamID).Scan(&chatID, &moved)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrStaleReview
	}
	if err != nil {
		return err
	}
	var id, kind string
	var publicationID *string
	var attempted *int64
	err = tx.QueryRow(ctx, `
		SELECT j.id, j.kind, a.chat_id, j.publication_id
		FROM delivery_job j LEFT JOIN delivery_attempt a ON a.job_id=j.id AND a.attempt=j.attempts
		-- Only a verified Telegram review can bind or replace an invitation.
		WHERE j.team_id=$1 AND j.attempts=$3 AND j.status='UNKNOWN' AND j.kind<>'SEAT_OFFER'
		  AND ($5::uuid IS NULL OR j.publication_id=$5)
		  AND (j.id=$2 OR (j.kind='REFRESH_PIN' AND a.chat_id IS DISTINCT FROM $4))
		ORDER BY (j.id=$2) DESC, j.created_at, j.id LIMIT 1 FOR UPDATE OF j`,
		r.TeamID, r.JobID, r.Attempt, chatID, r.PublicationID).Scan(&id, &kind, &attempted, &publicationID)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrStaleReview
	}
	if err != nil {
		return err
	}
	// Only ReadPin issues opaque review IDs. Legacy notifications with no
	// recorded destination still use their own job ID and exact attempt.
	if kind == "REFRESH_PIN" {
		if ReviewID(id, attempted, chatID) != r.JobID {
			return ErrStaleReview
		}
	} else {
		// Looking at the group cannot establish that a DM is absent.
		if attempted != nil && *attempted > 0 {
			if r.CheckedChatID != *attempted {
				return ErrStaleReview
			}
			chatID = *attempted
		}
		// An unbound pre-upgrade attempt is safe to identify by job alone
		// only if the team has never changed chats.
		needsChat := attempted == nil && moved || attempted != nil && *attempted != chatID
		if id != r.JobID || (needsChat || r.CheckedChatID != 0) && r.CheckedChatID != chatID {
			return ErrStaleReview
		}
	}
	if publicationID != nil {
		// Reserve a found address before any edit. A different publication
		// must never be overwritten, even if a captain entered its number.
		tag, err := tx.Exec(ctx, `UPDATE publication SET chat_id=$3, message_id=$4,
			rendered_revision=NULL, content_hash=NULL
			WHERE team_id=$1 AND id=$2 AND NOT EXISTS (
				SELECT FROM publication WHERE chat_id=$3 AND message_id=$4 AND id<>$2
			)`, r.TeamID, publicationID, chatID, messageID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrStaleReview
		}
	}
	// Keep evidence on the inspected attempt, independent of subsequent
	// retries, failed edits or supersession of the original job.
	_, err = tx.Exec(ctx, `
		INSERT INTO delivery_attempt(job_id, attempt, checked_at, checked_chat_id, checked_message_id)
		VALUES ($1, $2, clock_timestamp(), $3, $4)
		ON CONFLICT (job_id, attempt) DO UPDATE SET checked_at=excluded.checked_at,
			checked_chat_id=excluded.checked_chat_id, checked_message_id=excluded.checked_message_id`,
		id, r.Attempt, chatID, messageID)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
		UPDATE delivery_job SET
			status = CASE WHEN kind <> 'REFRESH_PIN' AND $2::bigint IS NOT NULL THEN 'SENT'
				WHEN kind = 'REFRESH_PIN' AND payload->>'revision' IS NULL THEN 'SUPERSEDED'
				ELSE 'PENDING' END,
			message_id = $2, last_error = NULL, updated_at = clock_timestamp(), run_at = now()
		WHERE id = $1`, id, messageID)
	if err == nil && kind == "REFRESH_PIN" {
		return supersedePins(ctx, tx, r.TeamID, publicationID)
	}
	return err
}
