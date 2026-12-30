package games

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/LedLimon/quizzy/backend/internal/delivery"
	"github.com/LedLimon/quizzy/backend/internal/identity"
	"github.com/LedLimon/quizzy/backend/internal/teams"
)

type Queued struct {
	AcceptedAt time.Time `json:"acceptedAt"`
}

func (s Service) SendReminder(ctx context.Context, teamID, gameID string, caller identity.Actor, cmd Command) (Queued, error) {
	if !validID(gameID) {
		return Queued{}, teams.ErrNotFound
	}
	if len(cmd.Body) != 0 {
		return Queued{}, invalidField("", "Запрос не должен содержать тело")
	}
	cmd.Target = gameID + "\x00" + cmd.Target
	cmd.Body = []byte("{}")
	var result Queued
	err := s.withActor(ctx, teamID, caller, teams.Participate, gameTx{writeIDs: []string{gameID}}, func(tx pgx.Tx, a actor) error {
		d, err := readDraft(ctx, tx, a.teamID, gameID)
		if err != nil {
			return err
		}
		if !a.manages(d) {
			return teams.ErrRoleRequired
		}
		result, err = runCommand(ctx, tx, a, "sendReminder", cmd, func([]byte) (Queued, error) {
			now := s.Access.Now().UTC()
			if d.Status != "PUBLISHED" || d.Frozen || !d.StartsAt.After(now) || d.BookingStatus == "DECLINED" {
				return Queued{}, ErrState
			}
			// A manual command has its own identity and never consumes a scheduled slot.
			rule := "manual:" + a.userID + ":" + cmd.Key
			if err := d.enqueueSlot(ctx, tx, "REMINDER", rule, now); err != nil {
				return Queued{}, err
			}
			return Queued{now}, audit(ctx, tx, a, d, "REMINDER_REQUESTED", map[string]any{"timingVersion": d.TimingVersion})
		})
		return err
	})
	return result, err
}

// Carry only changed, player-facing values. The organizer's private notes,
// access credentials and the rest of the PATCH never enter the outbox.
type gameChanges struct {
	Previous      map[string]json.RawMessage `json:"previous"`
	Current       map[string]json.RawMessage `json:"current"`
	TimingVersion int64                      `json:"timingVersion"`
}

func notificationChanges(changed []string, before, after map[string]json.RawMessage) (bool, gameChanges) {
	previous, current := make(map[string]json.RawMessage), make(map[string]json.RawMessage)
	reschedule := false
	for _, field := range changed {
		switch field {
		case "startsAt", "endsAt", "format", "venue", "address", "instructions", "price":
			previous[field], current[field] = before[field], after[field]
		case "bookingDeadlineAt", "reminders":
			reschedule = true
		}
	}
	return reschedule || len(previous) > 0, gameChanges{Previous: previous, Current: current}
}

func (d draft) enqueueEvent(ctx context.Context, tx pgx.Tx, kind string, at time.Time, payload any) error {
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	return (delivery.Queue{}).Enqueue(ctx, tx, delivery.Job{
		TeamID: d.TeamID, GameID: &d.ID, Kind: kind, Payload: data, RunAt: at,
		DedupeKey: fmt.Sprintf("%s:%s:%d", kind, d.ID, d.Version),
	})
}

// A second edit may arrive before the first message is sent. Keep the
// earliest previous value and the latest new value for every affected field.
// Never merge a send already in flight or an ambiguous result.
func (d draft) queueChanges(ctx context.Context, tx pgx.Tx, notice gameChanges, now time.Time) error {
	previous, current := notice.Previous, notice.Current
	rows, err := tx.Query(ctx, `WITH replaced AS (
		UPDATE delivery_job SET status='SUPERSEDED',lease_until=NULL,updated_at=clock_timestamp()
		WHERE team_id=$1 AND game_id=$2 AND kind='GAME_CHANGED' AND status IN ('PENDING','LEASED')
		RETURNING payload,created_at)
		SELECT payload FROM replaced ORDER BY created_at DESC`, d.TeamID, d.ID)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var old gameChanges
		if err := rows.Scan(&old); err != nil {
			return err
		}
		for k, v := range old.Previous {
			previous[k] = v
			if _, changed := current[k]; !changed {
				current[k] = old.Current[k]
			}
		}
	}
	if err := rows.Err(); err != nil || len(previous) == 0 {
		return err
	}
	notice.TimingVersion = d.TimingVersion
	return d.enqueueEvent(ctx, tx, "GAME_CHANGED", now, notice)
}

// Replanning replaces scheduled slots only. Keep a manual command and its
// lease until the game closes. Never revoke an in-flight or uncertain send.
func (d draft) revokeNotifications(ctx context.Context, tx pgx.Tx, closed bool) error {
	_, err := tx.Exec(ctx, `UPDATE delivery_job SET status='SUPERSEDED', lease_until=NULL, updated_at=clock_timestamp()
		WHERE team_id=$1 AND game_id=$2 AND status IN ('PENDING','LEASED')
		  AND (kind='BOOKING_CHECK' OR
			(kind='REMINDER' AND ($3 OR coalesce(payload->>'ruleId','') NOT LIKE 'manual:%')) OR
			(kind IN ('CHECK_BOOKING','BOOKING_DEADLINE','LOW_ROSTER') AND NOT EXISTS (
				SELECT FROM captain_task c WHERE c.team_id=$1 AND c.game_id=$2 AND c.status='OPEN'
					AND c.reason_key=delivery_job.dedupe_key)) OR ($3 AND (
			kind IN ('GAME_CHANGED','SEAT_OFFER','BOOK_NOW','LOW_ROSTER','BOOKING_DECLINED')
			OR (kind='PROMOTED' AND NOT (payload ? 'offerId'))
			OR payload ? 'taskId')))`, d.TeamID, d.ID, closed)
	return err
}

// The worker reads the final lineup. Even a full prebooked game needs its
// first check so a later departure can trigger a shortfall warning.
func (d draft) dueBookingRule(now time.Time) string {
	if rule := delivery.BookingDeadlineRule(d.BookingStatus, d.BookingDeadlineAt, now); rule != "" {
		return rule
	}
	if d.BookingStatus != "DECLINED" && !now.Before(d.StartsAt.Add(-24*time.Hour)) {
		return "dayBefore"
	}
	return ""
}

// Keep the identity of a warning that still applies. Its pending notification
// will render the new time, and an already delivered one must not be repeated.
func (d draft) rescheduleNotifications(ctx context.Context, tx pgx.Tx, now time.Time, bookingTimeChanged bool) error {
	rule := d.dueBookingRule(now)
	if _, err := tx.Exec(ctx, `UPDATE captain_task SET status='DISMISSED', version=version+1, updated_at=clock_timestamp()
		WHERE team_id=$1 AND game_id=$2 AND status='OPEN' AND
		((kind IN ('CHECK_BOOKING','BOOKING_DEADLINE') AND data->>'ruleId' IS DISTINCT FROM $3)
		OR (kind='LOW_ROSTER' AND $4))`, d.TeamID, d.ID, rule, d.awaitingPrebookingCheck); err != nil {
		return err
	}
	if rule != "" {
		due := d.BookingDeadlineAt
		if rule == "dayBefore" {
			due = &d.StartsAt
		}
		if _, err := tx.Exec(ctx, `UPDATE captain_task SET due_at=$3,version=version+1,updated_at=clock_timestamp()
			WHERE team_id=$1 AND game_id=$2 AND status='OPEN' AND kind IN ('CHECK_BOOKING','BOOKING_DEADLINE')
			AND due_at IS DISTINCT FROM $3`, d.TeamID, d.ID, due); err != nil {
			return err
		}
	}
	// A reminder or venue edit must not reopen an acknowledged check.
	// A moved prebooking still needs to record its new check, even if warned.
	if rule != "" && !d.awaitingPrebookingCheck {
		var covered bool
		if err := tx.QueryRow(ctx, `SELECT (prebooked AND prebooking_checked) OR EXISTS (
			SELECT FROM captain_task WHERE team_id=$1 AND game_id=$2 AND (
				(status='OPEN' AND kind IN ('CHECK_BOOKING','BOOKING_DEADLINE','LOW_ROSTER'))
				OR (NOT $3 AND $4='dayBefore' AND kind='CHECK_BOOKING' AND due_at=game.starts_at)))
			FROM game WHERE team_id=$1 AND id=$2`, d.TeamID, d.ID, bookingTimeChanged, rule).Scan(&covered); err != nil {
			return err
		}
		if covered {
			rule = ""
		}
	}
	if err := d.revokeNotifications(ctx, tx, false); err != nil {
		return err
	}
	return d.planNotifications(ctx, tx, now, rule)
}

// Plan against the game's saved zone and settings. Jobs carry rule identity,
// never a precomputed recipient list. Delivery rechecks the timing version.
func (d draft) planNotifications(ctx context.Context, tx pgx.Tx, now time.Time, catchUp string) error {
	type slot struct {
		kind, rule string
		at         time.Time
	}
	dayBefore := d.StartsAt.Add(-24 * time.Hour)
	slots := []slot{{"BOOKING_CHECK", "dayBefore", dayBefore}}
	if deadline := d.BookingDeadlineAt; deadline != nil {
		slots = append(slots, slot{"BOOKING_CHECK", "beforeDeadline", deadline.Add(-2 * time.Hour)},
			slot{"BOOKING_CHECK", "deadline", *deadline})
	}
	if d.Reminders.DayBefore {
		slots = append(slots, slot{"REMINDER", "dayBefore", dayBefore})
	}
	if d.Reminders.TwoHoursBefore {
		slots = append(slots, slot{"REMINDER", "twoHoursBefore", d.StartsAt.Add(-2 * time.Hour)})
	}
	if local := d.Reminders.LocalTime; local != nil {
		zone, err := time.LoadLocation(d.TimeZone)
		if err != nil {
			return err
		}
		clock, err := time.Parse("15:04", *local)
		if err != nil {
			return err
		}
		y, m, day := d.StartsAt.In(zone).Date()
		at := time.Date(y, m, day, clock.Hour(), clock.Minute(), 0, 0, zone)
		slots = append(slots, slot{"REMINDER", "localTime", at})
	}
	planned := make(map[time.Time]bool)
	for _, slot := range slots {
		// Only the current booking rule can run late. Keep its original
		// scheduledAt for retries and diagnostics. Never replay reminders.
		if !slot.at.Before(d.StartsAt) || !slot.at.After(now) && (slot.kind != "BOOKING_CHECK" || slot.rule != catchUp) {
			continue
		}
		if slot.kind == "REMINDER" {
			if planned[slot.at.UTC()] {
				continue // local time may coincide with the two-hour rule
			}
			planned[slot.at.UTC()] = true
		}
		if err := d.enqueueSlot(ctx, tx, slot.kind, slot.rule, slot.at); err != nil {
			return err
		}
	}
	return nil
}

func (d draft) enqueueSlot(ctx context.Context, tx pgx.Tx, kind, rule string, at time.Time) error {
	payload, err := json.Marshal(map[string]any{"timingVersion": d.TimingVersion, "ruleId": rule, "scheduledAt": at.UTC()})
	if err != nil {
		return err
	}
	return (delivery.Queue{}).Enqueue(ctx, tx, delivery.Job{
		TeamID: d.TeamID, GameID: &d.ID, Kind: kind, Payload: payload, RunAt: at.UTC(),
		DedupeKey: fmt.Sprintf("%s:%s:%d:%s", kind, d.ID, d.TimingVersion, rule),
	})
}
