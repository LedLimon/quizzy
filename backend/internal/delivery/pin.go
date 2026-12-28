package delivery

import (
	"context"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type Pin struct {
	Status           string      `json:"status"`
	CanPin           bool        `json:"canPin"`
	LastSuccessAt    *time.Time  `json:"lastSuccessAt"`
	ScheduleRevision int64       `json:"scheduleRevision"`
	RenderedRevision *int64      `json:"renderedRevision"`
	Review           *PinAttempt `json:"review,omitempty"`
}

type PinAttempt struct {
	JobID   string `json:"jobId"`
	Attempt int    `json:"attempt"`
}

// Keep the wire format and the original job/attempt for a known chat. A
// migration or missing legacy binding requires a new check in the current
// chat. Its opaque ID invalidates forms opened against any other destination.
func reviewID(id string, attempted *int64, current int64) string {
	if attempted != nil && *attempted == current {
		return id
	}
	return uuid.NewSHA1(uuid.MustParse(id), []byte(strconv.FormatInt(current, 10))).String()
}

// ReadPin returns the same snapshot for settings, publication and repair.
// An unresolved creation takes precedence over any newer revision. The bool
// distinguishes queued work from a team that has no delivery history yet.
func ReadPin(ctx context.Context, tx pgx.Tx, teamID string) (Pin, bool, error) {
	var pin Pin
	var review PinAttempt
	var current int64
	var attempted *int64
	var active bool
	err := tx.QueryRow(ctx, `
		WITH jobs AS (
			SELECT j.id, j.attempts, j.status, j.created_at, j.updated_at, a.chat_id, j.message_id,
				CASE WHEN payload->>'revision' ~ '^[0-9]{1,18}$'
					THEN (payload->>'revision')::bigint END AS revision
			FROM delivery_job j LEFT JOIN delivery_attempt a ON a.job_id=j.id AND a.attempt=j.attempts
			WHERE j.team_id = $1 AND j.kind = 'REFRESH_PIN'
		)
		SELECT t.schedule_revision, t.bot_can_deliver AND t.status = 'ACTIVE',
			(SELECT max(updated_at) FROM jobs WHERE status='SENT' AND chat_id=t.chat_id AND message_id > 0),
			(SELECT max(revision) FROM jobs WHERE status='SENT' AND chat_id=t.chat_id AND message_id > 0),
			EXISTS (SELECT FROM jobs WHERE status IN ('PENDING','LEASED','SENDING')
				AND (revision IS NULL OR revision = t.schedule_revision)),
			coalesce((SELECT CASE WHEN status='SENT' AND (chat_id IS DISTINCT FROM t.chat_id OR coalesce(message_id, 0) <= 0)
				THEN 'FAILED' ELSE status END FROM jobs WHERE revision = t.schedule_revision
				ORDER BY created_at DESC, updated_at DESC, id LIMIT 1), 'PENDING'),
			coalesce(u.id::text, ''), coalesce(u.attempts, 0), u.chat_id, t.chat_id
		FROM team t LEFT JOIN (
			SELECT id, attempts, chat_id FROM jobs WHERE status = 'UNKNOWN'
			ORDER BY created_at, id LIMIT 1
		) u ON true WHERE t.id = $1`, teamID).Scan(&pin.ScheduleRevision, &pin.CanPin,
		&pin.LastSuccessAt, &pin.RenderedRevision, &active, &pin.Status, &review.JobID, &review.Attempt,
		&attempted, &current)
	if pin.LastSuccessAt != nil {
		utc := pin.LastSuccessAt.UTC()
		pin.LastSuccessAt = &utc
	}
	switch {
	case review.JobID != "":
		review.JobID = reviewID(review.JobID, attempted, current)
		pin.Status, pin.Review = "UNKNOWN", &review
	case active:
		pin.Status = "PENDING"
	case pin.Status == "SENT":
		pin.Status = "DELIVERED"
	case pin.Status != "FAILED":
		pin.Status = "PENDING"
	}
	return pin, active, err
}

// Never discard an in-flight or uncertain creation. In particular Retry of
// revision N releases the pending N+1 instead of scheduling both messages.
func supersedePins(ctx context.Context, tx pgx.Tx, teamID string) error {
	_, err := tx.Exec(ctx, `
		UPDATE delivery_job j SET status = 'SUPERSEDED', updated_at = now()
		FROM team t WHERE t.id = $1 AND j.team_id = t.id
		  AND j.kind = 'REFRESH_PIN' AND j.status = 'PENDING'
		  AND j.payload->>'revision' <> t.schedule_revision::text`, teamID)
	return err
}
