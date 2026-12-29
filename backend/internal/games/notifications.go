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

// A leased job has not crossed the send boundary. Revoke its lease too,
// without discarding evidence of an in-flight or uncertain external call.
func (d draft) revokeNotifications(ctx context.Context, tx pgx.Tx, closed bool) error {
	_, err := tx.Exec(ctx, `UPDATE delivery_job SET status='SUPERSEDED', lease_until=NULL, updated_at=clock_timestamp()
		WHERE team_id=$1 AND game_id=$2 AND status IN ('PENDING','LEASED')
		  AND (kind IN ('REMINDER','BOOKING_CHECK') OR
			(kind IN ('CHECK_BOOKING','BOOKING_DEADLINE','LOW_ROSTER') AND NOT EXISTS (
				SELECT FROM captain_task c WHERE c.team_id=$1 AND c.game_id=$2 AND c.status='OPEN'
					AND c.reason_key=delivery_job.dedupe_key)) OR ($3 AND (
			kind IN ('GAME_CHANGED','SEAT_OFFER','BOOK_NOW','LOW_ROSTER','BOOKING_DECLINED')
			OR (kind='PROMOTED' AND NOT (payload ? 'offerId'))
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
	planned := make(map[time.Time]bool)
	for _, slot := range slots {
		// A late publication or a move inside the last day still needs
		// its first check. Never replay a missed player reminder.
		catchUp := d.awaitingPrebookingCheck && slot.kind == "BOOKING_CHECK" && slot.rule == "dayBefore"
		if !slot.at.Before(d.StartsAt) || !slot.at.After(now) && !catchUp {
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
