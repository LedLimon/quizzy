package games

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/LedLimon/quizzy/backend/internal/delivery"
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
	var starts time.Time
	var deadline *time.Time
	var booking string
	var prebooked, checked bool
	var count, minimum int
	var captain *string
	err := tx.QueryRow(ctx, `SELECT g.starts_at,g.booking_deadline_at,g.booking_status,g.prebooked,g.prebooking_checked,
		(SELECT count(*) FROM registration WHERE team_id=g.team_id AND game_id=g.id AND status='MAIN'),
		least(g.min_to_book,g.confirmed_seats),
		coalesce(m.id,(SELECT id FROM team_member WHERE team_id=g.team_id AND active AND role='ADMIN' ORDER BY id LIMIT 1))
		FROM game g LEFT JOIN team_member m ON m.team_id=g.team_id AND m.id=g.captain_id AND current_captain(g,m)
		WHERE g.team_id=$1 AND g.id=$2`, team, game).Scan(&starts, &deadline, &booking, &prebooked, &checked, &count, &minimum, &captain)
	if err != nil {
		return err
	}
	if !starts.After(now) {
		return nil
	}
	if rule == "dayBefore" {
		if now.Before(starts.Add(-24*time.Hour)) || prebooked && checked {
			return nil
		}
		if prebooked {
			// A later departure can now trigger LOW_ROSTER even if today's
			// check found a full team. Commit this with the check job.
			// A move within the last day can carry an open warning forward.
			var warned bool
			if err := tx.QueryRow(ctx, `UPDATE game SET prebooking_checked=true WHERE team_id=$1 AND id=$2
				RETURNING EXISTS (SELECT FROM captain_task WHERE team_id=$1 AND game_id=$2
					AND kind='CHECK_BOOKING' AND status='OPEN')`, team, game).Scan(&warned); err != nil {
				return err
			}
			if warned {
				return nil
			}
		}
	}
	if !delivery.BookingWarningDue(rule, booking, count, minimum, deadline, now) {
		return nil
	}
	kind := "CHECK_BOOKING"
	due := starts
	if rule != "dayBefore" {
		kind = "BOOKING_DEADLINE"
		due = *deadline
	}
	// Escalate a pending warning instead of leaving multiple open tasks.
	// Changing the reason key invalidates any queued, less urgent notification.
	key = "alert:" + key
	data := map[string]any{"ruleId": rule, "mainCount": count, "minimum": minimum}
	var task string
	err = tx.QueryRow(ctx, `UPDATE captain_task SET kind=$3,reason_key=$4,assignee_id=$5,data=$6,due_at=$7,
		version=version+1,updated_at=clock_timestamp()
		WHERE team_id=$1 AND game_id=$2 AND kind IN ('CHECK_BOOKING','BOOKING_DEADLINE') AND status='OPEN'
		RETURNING id`, team, game, kind, key, captain, data, due).Scan(&task)
	if errors.Is(err, pgx.ErrNoRows) {
		err = tx.QueryRow(ctx, `INSERT INTO captain_task(team_id,game_id,kind,reason_key,assignee_id,data,due_at)
				VALUES($1,$2,$3,$4,$5,$6,$7) RETURNING id`, team, game, kind, key, captain, data, due).Scan(&task)
	}
	if err != nil {
		return err
	}
	payload, err := json.Marshal(map[string]string{"taskId": task, "ruleId": rule})
	if err != nil {
		return err
	}
	if rule == "deadline" {
		if err := queueGameUpdate(ctx, tx, actor{teamID: team}, game, "deadline", key); err != nil {
			return err
		}
	}
	return (delivery.Queue{}).Enqueue(ctx, tx, delivery.Job{TeamID: team, GameID: &game, Kind: kind, DedupeKey: key, Payload: payload, RunAt: now})
}
