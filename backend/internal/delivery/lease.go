package delivery

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// PostgreSQL owns the lease clock. The monotonically increasing attempt also
// fences off a previous worker that resumes after another worker took over.
type lease struct {
	Job
	id      string
	attempt int
}

// Only SENDING may have created a new message. A crash during preparation
// or an edit is safe to retry, even if the process never recorded a result.
func (w Worker) recoverExpired(ctx context.Context) error {
	_, err := w.Pool.Exec(ctx, `
		UPDATE delivery_job SET
			status = CASE WHEN status = 'SENDING' THEN 'UNKNOWN' ELSE 'PENDING' END,
			last_error = CASE WHEN status = 'SENDING' THEN 'send lease expired' ELSE 'lease expired' END,
			lease_until = NULL, updated_at = now()
		WHERE id IN (
			SELECT id FROM delivery_job WHERE lease_until <= now()
			ORDER BY lease_until LIMIT 100 FOR UPDATE SKIP LOCKED
		)`)
	return err
}

func (w Worker) claim(ctx context.Context) (lease, error) {
	const query = `
		WITH candidate AS (
			SELECT j.id FROM delivery_job j JOIN team t ON t.id = j.team_id
			WHERE j.status = 'PENDING' AND j.run_at <= now()
			  AND t.bot_can_deliver
			  AND NOT EXISTS (
				SELECT FROM delivery_job active WHERE active.team_id = j.team_id
				  AND active.status IN ('LEASED', 'SENDING')
			  )
			ORDER BY j.run_at, j.id LIMIT 1 FOR UPDATE OF j SKIP LOCKED
		)
		UPDATE delivery_job j SET status = 'LEASED', attempts = attempts + 1,
			lease_until = now() + interval '1 minute', updated_at = now()
		FROM candidate WHERE j.id = candidate.id
		RETURNING j.id, j.attempts, j.team_id, j.game_id, j.kind, j.dedupe_key, j.payload, j.run_at`
	for {
		var l lease
		err := w.Pool.QueryRow(ctx, query).Scan(&l.id, &l.attempt, &l.TeamID, &l.GameID,
			&l.Kind, &l.DedupeKey, &l.Payload, &l.RunAt)
		// Two snapshots may choose different rows for one team. The partial
		// unique index arbitrates; the next snapshot skips that busy team.
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "uq_delivery_active_team" {
			continue
		}
		return l, err
	}
}

var errLeaseLost = errors.New("delivery lease lost")

// Commit the uncertainty boundary before the external call. No transaction
// or pool connection is held while the adapter waits for Telegram.
func (w Worker) start(ctx context.Context, l lease, edit bool) error {
	tag, err := w.Pool.Exec(ctx, `
		UPDATE delivery_job SET status = CASE WHEN $3 THEN 'LEASED' ELSE 'SENDING' END,
			updated_at = now()
		WHERE id = $1 AND attempts = $2 AND status = 'LEASED' AND lease_until > clock_timestamp()`,
		l.id, l.attempt, edit)
	return checkLease(tag, err)
}

func (w Worker) finish(ctx context.Context, l lease, result outcome) error {
	// Persist the result even when shutdown canceled the request.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	tag, err := w.Pool.Exec(ctx, `
		UPDATE delivery_job SET status = $3, last_error = NULLIF($4, ''),
			run_at = CASE WHEN $3 = 'PENDING' THEN now() + make_interval(secs => $5) ELSE run_at END,
			message_id = NULLIF($6::bigint, 0), lease_until = NULL, updated_at = now()
		WHERE id = $1 AND attempts = $2 AND status IN ('LEASED', 'SENDING')
		  AND lease_until > clock_timestamp()`,
		l.id, l.attempt, result.status, result.reason, result.delay.Seconds(), result.messageID)
	return checkLease(tag, err)
}

func checkLease(tag pgconn.CommandTag, err error) error {
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return errLeaseLost
	}
	return nil
}
