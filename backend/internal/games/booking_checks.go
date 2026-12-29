package games

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/LedLimon/quizzy/backend/internal/delivery"
)

// ProcessBookingChecks runs even with Telegram disabled. Complete the internal
// job, create the task and queue its notification in one database transaction.
// A crash before commit leaves the check pending. Skip locked games and jobs
// so a concurrent edit or cancellation can finish.
func (s Service) ProcessBookingChecks(ctx context.Context) error {
	now := s.Access.Now
	for range 100 {
		err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
			var id, team, game, key, rule string
			var valid bool
			if _, err := tx.Exec(ctx, "SET LOCAL lock_timeout='500ms'"); err != nil {
				return err
			}
			err := tx.QueryRow(ctx, `SELECT j.id,g.team_id,g.id,j.dedupe_key,coalesce(j.payload->>'ruleId',''),
				coalesce(g.status='PUBLISHED' AND g.roster_frozen_at IS NULL AND g.archived_at IS NULL
					AND g.starts_at>$1 AND j.payload->>'timingVersion'=g.timing_version::text
					AND j.dedupe_key='BOOKING_CHECK:'||g.id||':'||g.timing_version||':'||(j.payload->>'ruleId'),false)
				FROM delivery_job j JOIN game g ON (g.team_id,g.id)=(j.team_id,j.game_id)
				JOIN team t ON t.id=g.team_id AND t.status='ACTIVE'
				WHERE j.kind='BOOKING_CHECK' AND j.status='PENDING' AND j.run_at<=$1
				ORDER BY j.run_at,j.id LIMIT 1 FOR UPDATE OF g, j SKIP LOCKED`, now()).Scan(&id, &team, &game, &key, &rule, &valid)
			if err != nil {
				return err
			}
			status := "SUPERSEDED"
			if valid {
				status = "SENT"
				if err := checkBooking(ctx, tx, team, game, key, rule, now()); err != nil {
					return err
				}
			}
			_, err = tx.Exec(ctx, `UPDATE delivery_job SET status=$2,updated_at=clock_timestamp() WHERE id=$1 AND status='PENDING'`, id, status)
			return err
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
	}
	return nil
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
			if _, err := tx.Exec(ctx, "UPDATE game SET prebooking_checked=true WHERE team_id=$1 AND id=$2", team, game); err != nil {
				return err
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
