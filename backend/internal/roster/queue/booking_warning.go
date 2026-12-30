package queue

import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/LedLimon/quizzy/backend/internal/delivery"
)

type bookingCheck struct {
	rule, key string
	at        time.Time
}

// CheckBooking applies a due rule under the same game lock as roster changes.
// An ordinary shortfall was already evaluated on booking or departure. The
// daily check may add a due date but must respect a captain's acknowledgement.
func (g *Game) CheckBooking(ctx context.Context, tx pgx.Tx, rule, key string, now time.Time) error {
	return g.reconcileWarning(ctx, tx, bookingCheck{rule, key, now}, g.Prebooked)
}

type openWarning struct {
	ID, Kind, Key, Rule string
	Due                 *time.Time
	Shortfall           bool
}

// A full REQUESTED game still needs confirmation. If it later loses a player,
// the shortfall is a new reason to notify. A prebooking check, on the other
// hand, is already about the shortfall even though its kind is CHECK_BOOKING.
func (g *Game) warningReason(old openWarning, rule string, warnOnShortfall bool) (string, string, *time.Time) {
	switch {
	case rule != "" && rule != "dayBefore":
		return "BOOKING_DEADLINE", rule, g.BookingDeadlineAt
	case g.BookingStatus == "DECLINED" || g.Prebooked && !g.PrebookingChecked:
		return "", "", nil
	case g.shortfall():
		if old.Kind == "CHECK_BOOKING" && old.Shortfall || g.Prebooked && rule == "dayBefore" {
			return "CHECK_BOOKING", "dayBefore", &g.StartsAt
		}
		if old.Kind != "LOW_ROSTER" && !warnOnShortfall {
			return "", "", nil
		}
		if rule == "dayBefore" || old.Rule == "dayBefore" || old.Kind == "LOW_ROSTER" && old.Due != nil {
			return "LOW_ROSTER", "", &g.StartsAt
		}
		return "LOW_ROSTER", "", nil
	case rule == "dayBefore" || g.BookingStatus == "REQUESTED" && old.Kind == "CHECK_BOOKING" && !old.Shortfall:
		return "CHECK_BOOKING", "dayBefore", &g.StartsAt
	default:
		return "", "", nil
	}
}

func (g *Game) shortfall() bool {
	return (g.BookingStatus == "REQUESTED" || g.BookingStatus == "CONFIRMED") &&
		g.Roster.MainCount < min(g.Minimum, g.Roster.Capacity)
}

func (g *Game) reconcileWarning(ctx context.Context, tx pgx.Tx, check bookingCheck, warnOnShortfall bool) error {
	// Older games can have both warnings. Prefer the original shortfall and
	// retire any duplicate in this transaction, including its pending send.
	rows, err := tx.Query(ctx, `SELECT id,kind,reason_key,coalesce(data->>'ruleId',''),due_at,
			coalesce((data->>'shortfall')::boolean, $3 AND kind='CHECK_BOOKING')
		FROM captain_task WHERE team_id=$1 AND game_id=$2 AND status='OPEN'
			AND kind IN ('LOW_ROSTER','CHECK_BOOKING','BOOKING_DEADLINE')
		ORDER BY (kind='LOW_ROSTER') DESC,created_at,id FOR UPDATE`, g.TeamID, g.GameID, g.Prebooked)
	if err != nil {
		return err
	}
	open, err := pgx.CollectRows(rows, pgx.RowToStructByPos[openWarning])
	if err != nil {
		return err
	}
	var old openWarning
	if len(open) != 0 {
		old = open[0]
	}
	kind, rule, due := g.warningReason(old, check.rule, warnOnShortfall)

	for i, w := range open {
		if i == 0 && kind != "" {
			continue
		}
		if _, err := tx.Exec(ctx, `UPDATE captain_task SET status='DONE',version=version+1,updated_at=clock_timestamp()
			WHERE id=$1`, w.ID); err != nil {
			return err
		}
	}
	changed := old.Kind != kind || old.Rule != rule
	key := old.Key
	if changed {
		key = check.key
		if kind == "LOW_ROSTER" {
			key = kind + ":" + g.GameID + ":" + uuid.NewString()
		}
	}
	if len(open) > 1 || changed && old.ID != "" {
		if _, err := tx.Exec(ctx, `UPDATE delivery_job SET status='SUPERSEDED',lease_until=NULL,updated_at=clock_timestamp()
			WHERE team_id=$1 AND game_id=$2 AND kind IN ('LOW_ROSTER','CHECK_BOOKING','BOOKING_DEADLINE')
				AND status IN ('PENDING','LEASED') AND dedupe_key<>$3`, g.TeamID, g.GameID, key); err != nil {
			return err
		}
	}
	if kind == "" {
		return nil
	}
	data := map[string]any{"mainCount": g.Roster.MainCount, "minimum": min(g.Minimum, g.Roster.Capacity),
		"ruleId": rule, "shortfall": g.shortfall()}
	id := old.ID
	if id == "" {
		id = uuid.NewString()
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO captain_task(id,team_id,game_id,kind,reason_key,assignee_id,data,due_at)
		SELECT $3,g.team_id,g.id,$4,$5,coalesce(m.id,`+fallbackAdmin+`),$6,$7
		FROM game g LEFT JOIN team_member m ON m.team_id=g.team_id AND m.id=g.captain_id AND current_captain(g,m)
		WHERE g.team_id=$1 AND g.id=$2
		ON CONFLICT (id) DO UPDATE SET kind=excluded.kind,reason_key=excluded.reason_key,
			assignee_id=excluded.assignee_id,data=excluded.data,due_at=excluded.due_at,
			version=captain_task.version+1,updated_at=clock_timestamp()
		WHERE (captain_task.reason_key,captain_task.assignee_id,captain_task.data,captain_task.due_at)
			IS DISTINCT FROM (excluded.reason_key,excluded.assignee_id,excluded.data,excluded.due_at)`,
		g.TeamID, g.GameID, id, kind, key, data, due)
	if err != nil || !changed {
		return err
	}
	payload, err := json.Marshal(map[string]string{"taskId": id, "ruleId": rule})
	if err != nil {
		return err
	}
	return (delivery.Queue{}).Enqueue(ctx, tx, delivery.Job{
		TeamID: g.TeamID, GameID: &g.GameID, Kind: kind, DedupeKey: key, Payload: payload, RunAt: check.at,
	})
}
