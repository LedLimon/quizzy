package games

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/LedLimon/quizzy/backend/internal/delivery"
	"github.com/LedLimon/quizzy/backend/internal/roster/queue"
)

// ErrBookingCheck marks a failed check whose retry was durably scheduled.
var ErrBookingCheck = errors.New("booking check deferred")

// ProcessBookingChecks runs even with Telegram disabled. A fixed cutoff keeps
// retries out of this pass even when processing other games takes a long time.
func (s Service) ProcessBookingChecks(ctx context.Context) error {
	cutoff := s.Access.Now()
	var failures error
	for range 100 {
		if err := ctx.Err(); err != nil {
			return err
		}
		var checkErr error
		err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
			var id, team, game, key, rule string
			var valid bool
			var attempts int
			if _, err := tx.Exec(ctx, "SET LOCAL lock_timeout='500ms'"); err != nil {
				return err
			}
			err := tx.QueryRow(ctx, `SELECT j.id,g.team_id,g.id,j.dedupe_key,coalesce(j.payload->>'ruleId',''),j.attempts,
				coalesce(g.status='PUBLISHED' AND g.roster_frozen_at IS NULL AND g.archived_at IS NULL
					AND g.starts_at>$1 AND j.payload->>'timingVersion'=g.timing_version::text
					AND j.dedupe_key='BOOKING_CHECK:'||g.id||':'||g.timing_version||':'||(j.payload->>'ruleId'),false)
				FROM delivery_job j JOIN game g ON (g.team_id,g.id)=(j.team_id,j.game_id)
				JOIN team t ON t.id=g.team_id AND t.status='ACTIVE'
				WHERE j.kind='BOOKING_CHECK' AND j.status='PENDING' AND j.run_at<=$2
				ORDER BY j.run_at,j.id LIMIT 1 FOR UPDATE OF g, j SKIP LOCKED`, s.Access.Now(), cutoff).
				Scan(&id, &team, &game, &key, &rule, &attempts, &valid)
			if err != nil {
				return err
			}
			if !valid {
				_, err = tx.Exec(ctx, `UPDATE delivery_job SET status='SUPERSEDED',updated_at=clock_timestamp() WHERE id=$1`, id)
				return err
			}
			// Roll back the game, task and outbox together, retaining both row
			// locks until we have persisted the retry in the outer transaction.
			checkErr = pgx.BeginFunc(ctx, tx, func(sub pgx.Tx) error {
				if err := checkBooking(ctx, sub, team, game, key, rule, s.Access.Now()); err != nil {
					return err
				}
				_, err := sub.Exec(ctx, `UPDATE delivery_job SET status='SENT',attempts=attempts+1,
					last_error=NULL,updated_at=clock_timestamp() WHERE id=$1`, id)
				return err
			})
			if checkErr == nil {
				return nil
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			return retryBookingCheck(ctx, tx, id, attempts, cutoff, s.Access.Now())
		})
		if errors.Is(err, pgx.ErrNoRows) {
			break
		}
		if err != nil {
			// Failure to claim, persist or commit means we cannot make progress.
			return err
		}
		if checkErr != nil {
			failures = errors.Join(failures, checkErr)
		}
	}
	if failures != nil {
		return errors.Join(ErrBookingCheck, failures)
	}
	return nil
}

// Preserve the original due time on legacy jobs before moving run_at.
func retryBookingCheck(ctx context.Context, tx pgx.Tx, id string, attempts int, cutoff, now time.Time) error {
	if now.Before(cutoff) {
		now = cutoff
	}
	delay := min(5*time.Second<<min(attempts, 6), 5*time.Minute)
	_, err := tx.Exec(ctx, `UPDATE delivery_job SET attempts=attempts+1,
		payload=CASE WHEN pg_input_is_valid(payload->>'scheduledAt','timestamptz') THEN payload
			ELSE payload || jsonb_build_object('scheduledAt',run_at) END,
		run_at=$2,last_error='booking check failed',updated_at=clock_timestamp() WHERE id=$1`, id, now.Add(delay))
	return err
}

func checkBooking(ctx context.Context, tx pgx.Tx, team, game, key, rule string, now time.Time) error {
	g, err := queue.Lock(ctx, tx, team, game)
	if err != nil || !g.StartsAt.After(now) {
		return err
	}
	if rule == "dayBefore" {
		if now.Before(g.StartsAt.Add(-24*time.Hour)) || g.Prebooked && g.PrebookingChecked {
			return nil
		}
		if g.Prebooked {
			// A later departure can now trigger LOW_ROSTER even if today's
			// check found a full team. Commit this with the check job.
			if _, err := tx.Exec(ctx, `UPDATE game SET prebooking_checked=true WHERE team_id=$1 AND id=$2`, team, game); err != nil {
				return err
			}
			g.PrebookingChecked = true
		}
	}
	if err := g.Counts(ctx, tx); err != nil {
		return err
	}
	if !delivery.BookingWarningDue(rule, g.BookingStatus, g.Roster.MainCount, min(g.Minimum, g.Roster.Capacity), g.BookingDeadlineAt, now) {
		return nil
	}
	key = "alert:" + key
	if err := g.CheckBooking(ctx, tx, rule, key, now); err != nil {
		return err
	}
	if rule == "deadline" {
		return queueGameUpdate(ctx, tx, actor{teamID: team}, game, "deadline", key)
	}
	return nil
}
