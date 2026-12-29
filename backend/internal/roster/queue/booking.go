package queue

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// The caller holds the game lock. Only the final lineup matters, including
// everyone promoted by this change. A booking can have at most one of these
// problems at a time. Other tasks (e.g. changes from the catalog) are unrelated.
func (g *Game) BookingTasks(ctx context.Context, tx pgx.Tx, warnOnShortfall bool) error {
	kind := ""
	data := map[string]any{"mainCount": g.Roster.MainCount}
	switch {
	case g.BookingStatus == "DECLINED":
		kind = "BOOKING_DECLINED"
	case g.Prebooked && !g.PrebookingChecked:
		// The day-before worker owns the first shortfall check.
	case g.Roster.MainCount < min(g.Minimum, g.Roster.Capacity):
		// A smaller confirmed team requires explicit acceptance at booking.
		kind = "LOW_ROSTER"
		data["minimum"] = min(g.Minimum, g.Roster.Capacity)
	}

	_, err := tx.Exec(ctx, `
		UPDATE captain_task SET status='DONE', version=version+1, updated_at=clock_timestamp()
		WHERE team_id=$1 AND game_id=$2 AND status='OPEN' AND kind<>$3
			AND kind IN ('BOOK_NOW','LOW_ROSTER','BOOKING_DECLINED')`,
		g.TeamID, g.GameID, kind)
	if err != nil || kind == "" {
		return err
	}

	// Update the same warning until the condition clears. A subsequent
	// recurrence gets a new identity, so an old decision cannot hide it.
	tag, err := tx.Exec(ctx, `
		UPDATE captain_task SET data=$4, version=version+1, updated_at=clock_timestamp()
		WHERE team_id=$1 AND game_id=$2 AND status='OPEN' AND kind=$3`,
		g.TeamID, g.GameID, kind, data)
	if err != nil || tag.RowsAffected() > 0 {
		return err
	}
	// Once acknowledged, an improving headcount is not another warning.
	if kind == "LOW_ROSTER" && !warnOnShortfall {
		return nil
	}
	return g.openTask(ctx, tx, kind, kind+":"+g.GameID+":"+uuid.NewString(), data)
}

func (g *Game) openTask(ctx context.Context, tx pgx.Tx, kind, key string, data map[string]any) error {
	var id string
	err := tx.QueryRow(ctx, `
		INSERT INTO captain_task(team_id, game_id, assignee_id, kind, reason_key, data)
		SELECT g.team_id, g.id, coalesce(m.id, `+fallbackAdmin+`), $3, $4, $5 FROM game g
		LEFT JOIN team_member m ON m.team_id=g.team_id AND m.id=g.captain_id AND current_captain(g,m)
		WHERE g.team_id=$1 AND g.id=$2 RETURNING id`, g.TeamID, g.GameID, kind, key, data).Scan(&id)
	// A vacancy is a Mini App task for the administrator. There is no
	// captain to notify and no Telegram worker for this kind of task.
	if err != nil || kind == "NO_CAPTAIN" {
		return err
	}
	// The sender resolves the current captain and lineup by task ID at send
	// time, so a transfer does not require another notification.
	return g.enqueue(ctx, tx, kind, key, map[string]string{"taskId": id})
}
