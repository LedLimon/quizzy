package games

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/LedLimon/quizzy/backend/internal/delivery"
	"github.com/LedLimon/quizzy/backend/internal/identity"
)

type Pin struct {
	Status           string     `json:"status"`
	CanPin           bool       `json:"canPin"`
	LastSuccessAt    *time.Time `json:"lastSuccessAt"`
	ScheduleRevision int64      `json:"scheduleRevision"`
	RenderedRevision *int64     `json:"renderedRevision"`
}

var ErrPinUnknown = errors.New("check the previous Telegram message before retrying")

// RepairPin requests delivery of the current revision without touching games.
func (s Service) RepairPin(ctx context.Context, teamID string, caller identity.Actor, cmd Command) (Pin, error) {
	if len(cmd.Body) != 0 {
		return Pin{}, invalidField("", "Передай запрос без тела")
	}
	cmd.Body = []byte("{}")
	return scheduleCommand(ctx, s, teamID, caller, "repairPin", cmd, func(tx pgx.Tx, a actor, _ []byte) (Pin, error) {
		return enqueuePin(ctx, tx, a, "repair", cmd.Key)
	})
}

func enqueuePin(ctx context.Context, tx pgx.Tx, a actor, reason, key string) (Pin, error) {
	pin := Pin{Status: "PENDING"}
	if reason == "publish" || reason == "edit" {
		if _, err := tx.Exec(ctx, `
			UPDATE team SET schedule_revision = schedule_revision + 1, updated_at = now()
			WHERE id = $1`, a.teamID); err != nil {
			return Pin{}, err
		}
	}
	var unknown, active bool
	err := tx.QueryRow(ctx, `
		SELECT t.schedule_revision, t.bot_can_deliver,
			max(j.updated_at) FILTER (WHERE j.status = 'SENT'),
			max((j.payload->>'revision')::bigint) FILTER (WHERE j.status = 'SENT'),
			coalesce(bool_or(j.status = 'UNKNOWN'), false),
			coalesce(bool_or(j.status IN ('PENDING','LEASED','SENDING')), false)
		FROM team t LEFT JOIN delivery_job j ON j.team_id = t.id AND j.kind = 'REFRESH_PIN'
		WHERE t.id = $1 GROUP BY t.id`, a.teamID).Scan(&pin.ScheduleRevision, &pin.CanPin,
		&pin.LastSuccessAt, &pin.RenderedRevision, &unknown, &active)
	if err != nil {
		return Pin{}, err
	}
	pin.LastSuccessAt = utc(pin.LastSuccessAt)
	if unknown {
		if reason == "repair" {
			return Pin{}, ErrPinUnknown
		}
		pin.Status = "UNKNOWN"
	}
	if reason == "repair" && active {
		return pin, nil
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
