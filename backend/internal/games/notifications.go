package games

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/LedLimon/quizzy/backend/internal/delivery"
)

// Carry only changed, player-facing values. The organizer's private notes,
// access credentials and the rest of the PATCH never enter the outbox.
func notificationChanges(changed []string, before, after map[string]json.RawMessage) (bool, map[string]any) {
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
	if len(previous) == 0 {
		return reschedule, nil
	}
	return true, map[string]any{"previous": previous, "current": current}
}

func (d draft) enqueueEvent(ctx context.Context, tx pgx.Tx, kind string, payload map[string]any) error {
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	return (delivery.Queue{}).Enqueue(ctx, tx, delivery.Job{
		TeamID: d.TeamID, GameID: &d.ID, Kind: kind, Payload: data,
		DedupeKey: fmt.Sprintf("%s:%s:%d", kind, d.ID, d.Version),
	})
}

// A leased job has not crossed the send boundary. Revoke its lease too,
// without discarding evidence of an in-flight or uncertain external call.
func (d draft) revokeNotifications(ctx context.Context, tx pgx.Tx, closed bool) error {
	_, err := tx.Exec(ctx, `UPDATE delivery_job SET status='SUPERSEDED', lease_until=NULL, updated_at=clock_timestamp()
		WHERE team_id=$1 AND game_id=$2 AND status IN ('PENDING','LEASED')
		  AND (kind IN ('REMINDER','BOOKING_CHECK') OR ($3 AND (
			kind IN ('GAME_CHANGED','PROMOTED','SEAT_REMOVED','BOOK_NOW','LOW_ROSTER','SEAT_CONFLICT','BOOKING_DECLINED')
			OR payload ? 'taskId')))`, d.TeamID, d.ID, closed)
	return err
}

// Plan against the game's saved zone and settings. Jobs carry rule identity,
// never a precomputed recipient list. Delivery rechecks the timing version.
func (d draft) planNotifications(ctx context.Context, tx pgx.Tx, now time.Time) error {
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
	for _, slot := range slots {
		if !slot.at.After(now) || !slot.at.Before(d.StartsAt) {
			continue
		}
		payload, err := json.Marshal(map[string]any{"timingVersion": d.TimingVersion, "ruleId": slot.rule})
		if err != nil {
			return err
		}
		if err := (delivery.Queue{}).Enqueue(ctx, tx, delivery.Job{
			TeamID: d.TeamID, GameID: &d.ID, Kind: slot.kind, Payload: payload, RunAt: slot.at.UTC(),
			DedupeKey: fmt.Sprintf("%s:%s:%d:%s", slot.kind, d.ID, d.TimingVersion, slot.rule),
		}); err != nil {
			return err
		}
	}
	return nil
}
