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

// ReviewID preserves the original job/attempt for a known chat. A
// migration or missing legacy binding requires a new check in the current
// chat. Its opaque ID invalidates forms opened against any other destination.
func ReviewID(id string, attempted *int64, current int64) string {
	if attempted != nil && *attempted == current {
		return id
	}
	return uuid.NewSHA1(uuid.MustParse(id), []byte(strconv.FormatInt(current, 10))).String()
}

// ReadPin retains the team-wide snapshot for settings and legacy repair.
// An unresolved creation takes precedence over any newer revision. The bool
// distinguishes queued work from a team that has no delivery history yet.
func ReadPin(ctx context.Context, tx pgx.Tx, teamID string) (Pin, bool, error) {
	var pin Pin
	var review PinAttempt
	var current int64
	var attempted *int64
	var active, repairRequested bool
	err := tx.QueryRow(ctx, `
		WITH jobs AS (
			SELECT j.id, j.attempts, j.status, j.created_at, j.updated_at, a.chat_id, j.message_id,
				CASE WHEN payload->>'revision' ~ '^[0-9]{1,18}$'
					THEN (payload->>'revision')::bigint END AS revision
			FROM delivery_job j LEFT JOIN delivery_attempt a ON a.job_id=j.id AND a.attempt=j.attempts
			WHERE j.team_id = $1 AND j.kind = 'REFRESH_PIN'
		)
		SELECT t.schedule_revision, t.bot_can_deliver AND t.status = 'ACTIVE', t.pin_repair_id IS NOT NULL,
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
		) u ON true WHERE t.id = $1`, teamID).Scan(&pin.ScheduleRevision, &pin.CanPin, &repairRequested,
		&pin.LastSuccessAt, &pin.RenderedRevision, &active, &pin.Status, &review.JobID, &review.Attempt,
		&attempted, &current)
	if pin.LastSuccessAt != nil {
		utc := pin.LastSuccessAt.UTC()
		pin.LastSuccessAt = &utc
	}
	switch {
	case review.JobID != "":
		review.JobID = ReviewID(review.JobID, attempted, current)
		pin.Status, pin.Review = "UNKNOWN", &review
	case active:
		pin.Status = "PENDING"
	case repairRequested:
		// A historical success cannot prove the post survived loss of
		// access. Offer explicit repair once permissions are restored.
		pin.Status = "FAILED"
	case pin.Status == "SENT":
		pin.Status = "DELIVERED"
	case pin.Status != "FAILED":
		pin.Status = "PENDING"
	}
	return pin, active, err
}

// Never discard an in-flight or uncertain creation. In particular Retry of
// revision N releases the pending N+1 instead of scheduling both messages.
func supersedePins(ctx context.Context, tx pgx.Tx, teamID string, publicationID *string) error {
	_, err := tx.Exec(ctx, `
		UPDATE delivery_job j SET status = 'SUPERSEDED', updated_at = now()
		FROM team t WHERE t.id = $1 AND j.team_id = t.id
		  AND j.kind = 'REFRESH_PIN' AND j.status = 'PENDING'
		  AND j.publication_id IS NOT DISTINCT FROM $2::uuid
		  AND j.payload->>'revision' <> coalesce(
			(SELECT p.revision FROM publication p WHERE p.id=j.publication_id), t.schedule_revision)::text`, teamID, publicationID)
	return err
}

// Refresh fills a gap in the outbox, e.g. after restoring a database.
// The normal path already queued the latest revision in the writer's
// transaction. Never undo a permanent failure or bypass a review.
// An empty teamID checks all teams at startup and periodically.
func (w Worker) Refresh(ctx context.Context, teamID string) error {
	return w.refresh(ctx, teamID, nil)
}

func (w Worker) refresh(ctx context.Context, teamID string, publicationID *string) error {
	_, err := w.Pool.Exec(ctx, `
		WITH targets AS (
			SELECT t.id, t.chat_id, p.id AS publication_id, coalesce(p.revision,t.schedule_revision) AS revision
			FROM team t LEFT JOIN publication p ON p.team_id=t.id
			WHERE ($1='' OR t.id=nullif($1,'')::uuid) AND t.status='ACTIVE' AND t.bot_can_deliver
			  AND ($2::uuid IS NULL OR p.id=$2)
			  -- Never synthesize a send for a migrated post with unknown format.
			  AND (p.id IS NULL OR (p.format IS NOT NULL AND
				(p.rendered_revision IS DISTINCT FROM p.revision OR p.message_id IS NULL OR p.chat_id<>t.chat_id)))
			  -- A known post still needs its closing edit. A missing one
			  -- needs a replacement only while there are active games.
			  AND (p.message_id IS NOT NULL OR EXISTS (
				SELECT FROM game g WHERE g.team_id=t.id AND g.publication_id IS NOT DISTINCT FROM p.id
				  AND g.status='PUBLISHED' AND coalesce(g.ends_at,g.starts_at+interval '3 hours')>now()
			  ) OR (p.id IS NULL AND EXISTS (
				SELECT FROM delivery_job WHERE team_id=t.id AND kind='REFRESH_PIN' AND status='SENT'
			  )))
		), queued AS (
			INSERT INTO delivery_job(team_id, publication_id, kind, dedupe_key, payload)
			SELECT t.id, t.publication_id, 'REFRESH_PIN', 'sync:'||coalesce(t.publication_id,t.id)||':'||t.chat_id||':'||t.revision,
				jsonb_build_object('revision',t.revision,'reason','sync')
			FROM targets t
			WHERE t.revision > 0 AND NOT EXISTS (
				SELECT FROM delivery_job j LEFT JOIN delivery_attempt a ON a.job_id=j.id AND a.attempt=j.attempts
				WHERE j.team_id=t.id AND j.publication_id IS NOT DISTINCT FROM t.publication_id
				  AND j.kind='REFRESH_PIN' AND (
					j.status='UNKNOWN' OR (j.payload->>'revision'=t.revision::text AND
						(j.status IN ('PENDING','LEASED','SENDING','FAILED') OR
						 (j.status='SENT' AND a.chat_id=t.chat_id AND j.message_id>0)))
				)
			  )
			ON CONFLICT (dedupe_key) DO NOTHING RETURNING team_id, publication_id, payload
		)
		UPDATE delivery_job j SET status='SUPERSEDED', updated_at=now()
		FROM queued q WHERE j.team_id=q.team_id AND j.publication_id IS NOT DISTINCT FROM q.publication_id
		  AND j.kind='REFRESH_PIN' AND j.status='PENDING'
		  AND j.payload->>'revision' <> q.payload->>'revision'`, teamID, publicationID)
	return err
}
