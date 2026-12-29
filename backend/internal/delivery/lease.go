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
	hashJob   *string
	repairID  *string
	claimedAt time.Time
	notice    *notification
}

// No team delivery should race a chat migration, even when a DM is available.
const migrationPending = `EXISTS (
	SELECT FROM telegram_pending_migration WHERE t.chat_id IN (old_chat_id, new_chat_id)
)`

// The chat quota includes setup hints and attempts on superseded jobs.
const chatPaused = `EXISTS (
	SELECT FROM telegram_paused_chat p WHERE p.chat_id = t.chat_id
)`

// Only SENDING may have created a new message. A crash during preparation
// or an edit is safe to retry, even if the process never recorded a result.
// All kinds share one team lease. Filter only when claiming new work.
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
			WHERE j.status = 'PENDING' AND j.run_at <= coalesce($3::timestamptz,now())
			  AND ($1::text[] IS NULL OR j.kind = ANY($1))
			  AND t.status = 'ACTIVE' AND NOT ` + migrationPending + `
			  AND (
				(CASE WHEN $2 THEN t.bot_can_send ELSE t.bot_can_deliver END AND NOT ` + chatPaused + `)
				OR ($2 AND j.kind <> 'PROMOTED' AND EXISTS (
					SELECT FROM captain_task c
					JOIN team_member m ON m.team_id=c.team_id AND m.id=c.assignee_id
					JOIN app_user u ON u.id=m.user_id
					WHERE c.team_id=j.team_id AND c.game_id=j.game_id AND c.reason_key=j.dedupe_key
					  AND c.status='OPEN' AND u.can_dm
				))
			  )
			  AND (j.kind <> 'REFRESH_PIN' OR NOT EXISTS (
				SELECT FROM delivery_job u WHERE u.team_id = j.team_id
				  AND u.kind = 'REFRESH_PIN' AND u.status = 'UNKNOWN'
				  AND u.publication_id IS NOT DISTINCT FROM j.publication_id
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
				candidate.chat_id, j.updated_at, j.publication_id
		), recorded AS (
			INSERT INTO delivery_attempt(job_id, attempt, chat_id)
			SELECT id, attempts, chat_id FROM claimed
		)
		SELECT * FROM claimed`
	kinds := w.kinds
	if w.Kind != "" {
		kinds = []string{w.Kind}
	}
	for {
		var l lease
		var now *time.Time
		if w.now != nil {
			now = new(w.now())
		}
		err := w.Pool.QueryRow(ctx, query, kinds, w.kinds != nil, now).Scan(&l.id, &l.attempt, &l.TeamID, &l.GameID,
			&l.Kind, &l.DedupeKey, &l.Payload, &l.RunAt, &l.ChatID, &l.claimedAt, &l.PublicationID)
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
	if err := w.Pool.QueryRow(ctx, "SELECT pin_repair_id FROM team WHERE id=$1", l.TeamID).Scan(&l.repairID); err != nil {
		return err
	}
	if l.PublicationID != nil {
		// The publication retains the current address even if the latest
		// job is missing from a restored outbox. Older SENT rows must
		// never redirect an edit to a previous incarnation of the post.
		return w.Pool.QueryRow(ctx, `
			SELECT CASE
					WHEN p.message_id IS NOT NULL THEN p.chat_id IS DISTINCT FROM $3
					-- An observed deletion or ABSENT releases only the checked chat.
					WHEN h.id IS NOT NULL THEN h.chat_id IS DISTINCT FROM $3 OR h.message_id IS NOT NULL
					-- No history: only a new, never delivered publication can be sent.
					ELSE p.format IS NULL OR p.last_success_at IS NOT NULL
				END, coalesce(p.message_id,0),
				p.message_id IS NOT NULL AND p.rendered_revision IS NULL AND coalesce(h.manual,true),
				p.content_hash
			FROM publication p LEFT JOIN LATERAL (
				SELECT id, chat_id, message_id, manual FROM publication_message_history
				WHERE team_id=p.team_id AND publication_id=p.id
				ORDER BY observed_at DESC, confirmed, id LIMIT 1
			) h ON true WHERE p.team_id=$1 AND p.id=$2`,
			l.TeamID, l.PublicationID, l.ChatID).Scan(&l.checkChat, &l.PinMessageID, &l.manualPin, &l.PinHash)
	}
	err := w.Pool.QueryRow(ctx, `
		SELECT chat_id IS DISTINCT FROM $2 OR coalesce(message_id <= 0, false),
			CASE WHEN chat_id = $2 THEN coalesce(message_id, 0) ELSE 0 END,
			manual, CASE WHEN confirmed AND NOT $3 THEN pin_hash END, CASE WHEN pin_hash IS NOT NULL THEN id END
		FROM publication_message_history
		WHERE team_id=$1 AND publication_id IS NULL
		ORDER BY observed_at DESC, confirmed, id LIMIT 1`, l.TeamID, l.ChatID, l.repairID != nil).Scan(
		&l.checkChat, &l.PinMessageID, &l.manualPin, &l.PinHash, &l.hashJob)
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
		if l.notice != nil {
			// Same order as a roster write. Read the resulting lineup in
			// a fresh snapshot after any concurrent change has committed.
			if _, err := tx.Exec(ctx, "SELECT id FROM game WHERE team_id=$1 AND id=$2 FOR SHARE", l.TeamID, l.GameID); err != nil {
				return err
			}
		}
		// A game writer can have the team locked when we arrive. Take
		// the publication revision snapshot only after that writer commits.
		if l.PublicationID != nil {
			if _, err := tx.Exec(ctx, "SELECT id FROM team WHERE id=$1 FOR SHARE", l.TeamID); err != nil {
				return err
			}
		}
		err := tx.QueryRow(ctx, `
		WITH target AS (
			SELECT id, status, bot_can_deliver, chat_id, schedule_revision
			FROM team WHERE id = $3 FOR SHARE
		), decision AS (
			SELECT CASE
				WHEN t.status <> 'ACTIVE' THEN 'FAILED'
				WHEN t.chat_id <> $4 OR `+migrationPending+` THEN 'PENDING'
				-- Notifications check permissions and pauses for the actual destination in bind.
				WHEN NOT $6 AND (NOT t.bot_can_deliver OR `+chatPaused+`) THEN 'PENDING'
				WHEN j.kind = 'REFRESH_PIN' AND j.payload->>'revision' <> coalesce(
					(SELECT revision FROM publication WHERE id=j.publication_id), t.schedule_revision)::text THEN 'SUPERSEDED'
				WHEN j.kind = 'REFRESH_PIN' AND EXISTS (
					SELECT FROM delivery_job u WHERE u.team_id = j.team_id
					  AND u.kind = 'REFRESH_PIN' AND u.status = 'UNKNOWN'
					  AND u.publication_id IS NOT DISTINCT FROM j.publication_id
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
		RETURNING j.status`, l.id, l.attempt, l.TeamID, l.ChatID, edit, l.notice != nil).Scan(&status)
		if err == nil && (status == "SENDING" || status == "LEASED") && l.notice != nil {
			status, err = l.notice.bind(ctx, tx, l)
		}
		// If an edit reaches Telegram but its reply is lost, the previous
		// hash is no longer proof of what is visible (including A -> B -> A).
		if err == nil && status == "LEASED" && l.PublicationID != nil {
			_, err = tx.Exec(ctx, "UPDATE publication SET content_hash=NULL WHERE id=$1", l.PublicationID)
		}
		if err == nil && status == "LEASED" && l.hashJob != nil {
			_, err = tx.Exec(ctx, "UPDATE delivery_job SET pin_hash=NULL WHERE id=$1", *l.hashJob)
		}
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return errLeaseLost
	}
	if err == nil && status != "LEASED" && status != "SENDING" {
		return errSkipped
	}
	return err
}

// Only Telegram's explicit "message to edit not found" invalidates an
// address. Release the lease so the next attempt renders a fresh snapshot
// and checks for active games before creating a replacement.
func (w Worker) recordDeletion(ctx context.Context, l lease) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	tag, err := w.Pool.Exec(ctx, `
		WITH observed AS (
			UPDATE delivery_job SET status='PENDING', lease_until=NULL, updated_at=clock_timestamp()
			WHERE id=$1 AND attempts=$2 AND kind='REFRESH_PIN' AND lease_until > clock_timestamp()
			  AND status='LEASED'
			RETURNING id, attempts, publication_id
		), addressed AS (
			UPDATE publication p SET message_id=NULL, rendered_revision=NULL, content_hash=NULL
			FROM observed o WHERE p.id=o.publication_id
		)
		UPDATE delivery_attempt a SET pin_observed_at=clock_timestamp()
		FROM observed o WHERE a.job_id=o.id AND a.attempt=o.attempts`, l.id, l.attempt)
	return checkLease(tag, err)
}

func (w Worker) finish(ctx context.Context, l lease, result outcome) error {
	// Persist the result even when shutdown canceled the request.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	var finished bool
	err := w.Pool.QueryRow(ctx, `
		WITH pause AS (
			UPDATE delivery_attempt SET retry_at = now() + make_interval(secs => $5)
			WHERE job_id = $1 AND attempt = $2 AND $7
		), finished AS (
			UPDATE delivery_job SET status = $3, last_error = NULLIF($4, ''),
				run_at = CASE WHEN $3 = 'PENDING' THEN now() + make_interval(secs => $5) ELSE run_at END,
				message_id = NULLIF($6::bigint, 0), lease_until = NULL, updated_at = now(), pin_hash=$8
			WHERE id = $1 AND attempts = $2 AND status IN ('LEASED', 'SENDING')
			  AND lease_until > clock_timestamp()
			RETURNING team_id, kind, publication_id, payload, updated_at
		), delivered AS (
			UPDATE publication p SET chat_id=$11, message_id=$6,
				rendered_revision=(f.payload->>'revision')::bigint, content_hash=$8, last_success_at=f.updated_at
			FROM finished f WHERE p.id=f.publication_id AND $3='SENT'
		), refused_dm AS (
			UPDATE app_user SET can_dm=false, version=version+1, updated_at=clock_timestamp()
			WHERE telegram_user_id=$13 AND $13>0 AND version=$14 AND EXISTS (SELECT FROM finished)
		), denied AS (
			UPDATE team t SET bot_can_deliver=false, bot_can_send=false,
				bot_checked_at=$10, updated_at=now()
			FROM finished f WHERE f.team_id=t.id AND (f.kind='REFRESH_PIN' OR $15) AND $9
			  AND t.chat_id=$11 AND (t.bot_checked_at IS NULL OR t.bot_checked_at <= $10)
		), restored AS (
			UPDATE team t SET pin_repair_id=NULL FROM finished f
			WHERE f.team_id=t.id AND f.kind='REFRESH_PIN' AND $3='SENT'
			  AND t.chat_id=$11 AND t.bot_can_deliver AND t.pin_repair_id=$12
			RETURNING t.id
		), resolved AS (
			UPDATE captain_task c SET status='DONE', version=version+1, updated_at=clock_timestamp()
			FROM restored r WHERE c.team_id=r.id AND c.kind='PIN_REPAIR' AND c.status='OPEN'
		)
		SELECT EXISTS(SELECT FROM finished)`,
		l.id, l.attempt, result.status, result.reason, result.delay.Seconds(), result.messageID, result.rateLimited,
		result.pinHash, result.reason == ErrAccessDenied.Error(), l.claimedAt, l.ChatID, l.repairID,
		result.deniedDM, result.dmVersion, l.notice != nil && l.notice.chatID == l.ChatID).Scan(&finished)
	if err == nil && !finished {
		return errLeaseLost
	}
	if err == nil && l.Kind == "REFRESH_PIN" && result.status == "SENT" && w.Kind == "REFRESH_PIN" {
		return w.refresh(ctx, l.TeamID, l.PublicationID)
	}
	return err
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
