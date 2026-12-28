package games

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/LedLimon/quizzy/backend/internal/delivery"
	"github.com/LedLimon/quizzy/backend/internal/identity"
)

type Pin = delivery.Pin

var ErrPinUnknown = errors.New("check the previous Telegram message before retrying")

type pinDecision struct {
	delivery.PinAttempt
	Decision  string `json:"decision"`
	MessageID int64  `json:"messageId"`
}

func parsePinDecision(body []byte) (pinDecision, error) {
	var d pinDecision
	fields, err := decodeObject(body, &d)
	if err != nil {
		return d, err
	}
	if !validID(d.JobID) || !present(fields["attempt"]) || d.Attempt < 0 || d.Attempt > math.MaxInt32 {
		return d, invalidField("", "Проверь данные попытки доставки")
	}
	d.JobID = strings.ToLower(d.JobID)
	switch d.Decision {
	case "ABSENT":
		if exactFields(fields, "jobId", "attempt", "decision") {
			return d, nil
		}
	case "FOUND":
		if exactFields(fields, "jobId", "attempt", "decision", "messageId") && d.MessageID > 0 && d.MessageID <= maxExactInteger {
			return d, nil
		}
		return d, invalidField("messageId", "Укажи номер найденного сообщения")
	}
	return d, invalidField("decision", "Проверь результат поиска сообщения")
}

// RepairPin requests delivery of the current revision without touching games.
func (s Service) RepairPin(ctx context.Context, teamID string, caller identity.Actor, cmd Command) (Pin, error) {
	var d pinDecision
	if len(cmd.Body) == 0 {
		cmd.Body = []byte("{}")
	} else {
		var err error
		d, err = parsePinDecision(cmd.Body)
		if err != nil {
			return Pin{}, err
		}
	}
	return scheduleCommand(ctx, s, teamID, caller, "repairPin", cmd, func(tx pgx.Tx, a actor, _ []byte) (Pin, error) {
		if d.Decision != "" {
			pin, _, err := delivery.ReadPin(ctx, tx, a.teamID)
			if err != nil {
				return Pin{}, err
			}
			// Bind the decision to this team's visible REFRESH_PIN, never a
			// notification or a different attempt of the same job.
			if pin.Review == nil || *pin.Review != d.PinAttempt {
				return Pin{}, ErrPinUnknown
			}
			review := delivery.Review{TeamID: a.teamID, JobID: d.JobID, Attempt: d.Attempt}
			if d.Decision == "FOUND" {
				err = review.Confirm(ctx, tx, d.MessageID)
			} else {
				err = review.Retry(ctx, tx)
			}
			if errors.Is(err, delivery.ErrStaleReview) {
				return Pin{}, ErrPinUnknown
			}
			if err != nil {
				return Pin{}, err
			}
			pin, active, err := delivery.ReadPin(ctx, tx, a.teamID)
			// A historical success cannot confirm the newly checked post.
			if err != nil || active || pin.Review != nil {
				return pin, err
			}
		}
		return enqueuePin(ctx, tx, a, "repair", cmd.Key)
	})
}

func enqueuePin(ctx context.Context, tx pgx.Tx, a actor, reason, key string) (Pin, error) {
	if reason == "publish" || reason == "edit" {
		if _, err := tx.Exec(ctx, `
			UPDATE team SET schedule_revision = schedule_revision + 1, updated_at = now()
			WHERE id = $1`, a.teamID); err != nil {
			return Pin{}, err
		}
	}
	pin, active, err := delivery.ReadPin(ctx, tx, a.teamID)
	if err != nil {
		return Pin{}, err
	}
	if reason == "repair" {
		if pin.Review != nil {
			return Pin{}, ErrPinUnknown
		}
		if active {
			return pin, nil
		}
		pin.Status = "PENDING"
	}
	payload, err := json.Marshal(map[string]any{"revision": pin.ScheduleRevision, "reason": reason})
	if err != nil {
		return Pin{}, err
	}
	err = (delivery.Queue{}).Enqueue(ctx, tx, delivery.Job{
		TeamID: a.teamID, Kind: "REFRESH_PIN", DedupeKey: reason + ":" + a.teamID + ":" + a.userID + ":" + key, Payload: payload,
	})
	return pin, err
}
