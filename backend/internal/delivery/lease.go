package delivery

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// PostgreSQL owns the lease clock. The monotonically increasing attempt also
// fences off a previous worker that resumes after another worker took over.
type lease struct {
	Job
	id        string
	attempt   int
	checkChat bool
	manualPin bool
}

// Keep a 429 effective even after its job is superseded. Only pre-upgrade
// attempts lack a destination, so conservatively pause their original team.
const chatPaused = `(EXISTS (
	SELECT FROM telegram_pending_migration WHERE t.chat_id IN (old_chat_id, new_chat_id)
) OR EXISTS (
	SELECT FROM telegram_paused_chat p WHERE p.chat_id = t.chat_id
))`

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
			SELECT j.id, t.chat_id FROM delivery_job j JOIN team t ON t.id = j.team_id
			WHERE j.status = 'PENDING' AND j.run_at <= now()
			  AND t.status = 'ACTIVE' AND t.bot_can_deliver
			  AND NOT ` + chatPaused + `
			  AND (j.kind <> 'REFRESH_PIN' OR NOT EXISTS (
				SELECT FROM delivery_job u WHERE u.team_id = j.team_id
				  AND u.kind = 'REFRESH_PIN' AND u.status = 'UNKNOWN'
			  ))
			  AND NOT EXISTS (
				SELECT FROM delivery_job active WHERE active.team_id = j.team_id
				  AND active.status IN ('LEASED', 'SENDING')
			  )
			ORDER BY j.run_at, j.id LIMIT 1 FOR UPDATE OF j SKIP LOCKED
		), claimed AS (
			UPDATE delivery_job j SET status = 'LEASED', attempts = attempts + 1,
				lease_until = now() + interval '1 minute', updated_at = now()
			FROM candidate WHERE j.id = candidate.id
			RETURNING j.id, j.attempts, j.team_id, j.game_id, j.kind, j.dedupe_key, j.payload, j.run_at,
				candidate.chat_id
		), recorded AS (
			INSERT INTO delivery_attempt(job_id, attempt, chat_id)
			SELECT id, attempts, chat_id FROM claimed
		)
		SELECT * FROM claimed`
	for {
		var l lease
		err := w.Pool.QueryRow(ctx, query).Scan(&l.id, &l.attempt, &l.TeamID, &l.GameID,
			&l.Kind, &l.DedupeKey, &l.Payload, &l.RunAt, &l.ChatID)
		// Two snapshots may choose different rows for one team. The partial
		// unique index arbitrates; the next snapshot skips that busy team.
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "uq_delivery_active_team" {
			continue
		}
		if err == nil && l.Kind == "REFRESH_PIN" {
			err = w.pinTarget(ctx, &l)
		}
		return l, err
	}
}

// Re-read after winning the unique lease. A fast previous worker may have
// committed a creation since the claim statement took its snapshot. A newer
// operator check (including ABSENT) replaces all older evidence.
func (w Worker) pinTarget(ctx context.Context, l *lease) error {
	err := w.Pool.QueryRow(ctx, `
		SELECT chat_id IS DISTINCT FROM $2 OR coalesce(message_id <= 0, false),
			CASE WHEN chat_id = $2 THEN coalesce(message_id, 0) ELSE 0 END, manual
		FROM (
			SELECT a.chat_id, coalesce(j.message_id, 0) AS message_id, j.updated_at AS observed_at, false AS manual
			FROM delivery_job j LEFT JOIN delivery_attempt a ON a.job_id=j.id AND a.attempt=j.attempts
			WHERE j.team_id=$1 AND j.kind='REFRESH_PIN' AND j.status='SENT'
			UNION ALL
			SELECT a.checked_chat_id, a.checked_message_id, a.checked_at, true
			FROM delivery_job j JOIN delivery_attempt a ON a.job_id=j.id
			WHERE j.team_id=$1 AND j.kind='REFRESH_PIN' AND a.checked_at IS NOT NULL
		) history ORDER BY observed_at DESC LIMIT 1`, l.TeamID, l.ChatID).Scan(&l.checkChat, &l.PinMessageID, &l.manualPin)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	return err
}

var errLeaseLost = errors.New("delivery lease lost")
var errSkipped = errors.New("prepared delivery no longer applicable")

// Commit the uncertainty boundary before the external call. No transaction
// or pool connection is held while the adapter waits for Telegram.
func (w Worker) start(ctx context.Context, l lease, edit bool) error {
	// Serialize the send boundary with disconnect, migration and rights
	// changes. Releasing a paused job cannot spin: claim checks the same gates.
	// Match the inbox migration reservation. Take a fresh snapshot after
	// the lock, so a migration committed during preparation is visible.
	var status string
	err := pgx.BeginFunc(ctx, w.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", l.ChatID); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `
		WITH target AS (
			SELECT id, status, bot_can_deliver, chat_id, schedule_revision
			FROM team WHERE id = $3 FOR SHARE
		), decision AS (
			SELECT CASE
				WHEN t.status <> 'ACTIVE' THEN 'FAILED'
				WHEN NOT t.bot_can_deliver OR t.chat_id <> $4 THEN 'PENDING'
				WHEN `+chatPaused+` THEN 'PENDING'
				WHEN j.kind = 'REFRESH_PIN' AND j.payload->>'revision' <> t.schedule_revision::text THEN 'SUPERSEDED'
				WHEN j.kind = 'REFRESH_PIN' AND EXISTS (
					SELECT FROM delivery_job u WHERE u.team_id = j.team_id
					  AND u.kind = 'REFRESH_PIN' AND u.status = 'UNKNOWN'
				) THEN 'PENDING'
				WHEN $5 THEN 'LEASED' ELSE 'SENDING'
			END AS status FROM target t, delivery_job j WHERE j.id = $1
		)
		UPDATE delivery_job j SET status = d.status,
			lease_until = CASE WHEN d.status IN ('LEASED','SENDING') THEN j.lease_until END,
			last_error = CASE WHEN d.status = 'FAILED' THEN 'team disconnected' END,
			updated_at = now()
		FROM decision d WHERE j.id = $1 AND j.attempts = $2 AND j.status = 'LEASED'
		  AND j.lease_until > clock_timestamp()
		RETURNING j.status`, l.id, l.attempt, l.TeamID, l.ChatID, edit).Scan(&status)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return errLeaseLost
	}
	if err == nil && status != "LEASED" && status != "SENDING" {
		return errSkipped
	}
	return err
}

func (w Worker) finish(ctx context.Context, l lease, result outcome) error {
	// Persist the result even when shutdown canceled the request.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	tag, err := w.Pool.Exec(ctx, `
		WITH pause AS (
			UPDATE delivery_attempt SET retry_at = now() + make_interval(secs => $5)
			WHERE job_id = $1 AND attempt = $2 AND $7
		)
		UPDATE delivery_job SET status = $3, last_error = NULLIF($4, ''),
			run_at = CASE WHEN $3 = 'PENDING' THEN now() + make_interval(secs => $5) ELSE run_at END,
			message_id = NULLIF($6::bigint, 0), lease_until = NULL, updated_at = now()
		WHERE id = $1 AND attempts = $2 AND status IN ('LEASED', 'SENDING')
		  AND lease_until > clock_timestamp()`,
		l.id, l.attempt, result.status, result.reason, result.delay.Seconds(), result.messageID, result.rateLimited)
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
