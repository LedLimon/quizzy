package queue

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// BookingTasks runs after the venue response and any automatic promotions.
func (g *Game) BookingTasks(ctx context.Context, tx pgx.Tx) error {
	if err := g.reconcileWarning(ctx, tx, bookingCheck{}, true); err != nil {
		return err
	}
	declined := g.BookingStatus == "DECLINED"
	_, err := tx.Exec(ctx, `
		UPDATE captain_task SET status='DONE', version=version+1, updated_at=clock_timestamp()
		WHERE team_id=$1 AND game_id=$2 AND status='OPEN'
			AND (kind='BOOK_NOW' OR (kind='BOOKING_DECLINED' AND NOT $3))`,
		g.TeamID, g.GameID, declined)
	if err != nil || !declined {
		return err
	}
	data := map[string]any{"mainCount": g.Roster.MainCount}
	tag, err := tx.Exec(ctx, `
		UPDATE captain_task SET data=$3, version=version+1, updated_at=clock_timestamp()
		WHERE team_id=$1 AND game_id=$2 AND status='OPEN' AND kind='BOOKING_DECLINED'`,
		g.TeamID, g.GameID, data)
	if err != nil || tag.RowsAffected() > 0 {
		return err
	}
	return g.openTask(ctx, tx, "BOOKING_DECLINED", "BOOKING_DECLINED:"+g.GameID+":"+uuid.NewString(), data)
}

func (g *Game) openTask(ctx context.Context, tx pgx.Tx, kind, key string, data map[string]any) error {
	var id string
	err := tx.QueryRow(ctx, `
		INSERT INTO captain_task(team_id, game_id, assignee_id, kind, reason_key, data)
		SELECT g.team_id, g.id, coalesce(m.id, `+fallbackAdmin+`), $3, $4, $5 FROM game g
		LEFT JOIN team_member m ON m.team_id=g.team_id AND m.id=g.captain_id AND current_captain(g,m)
		WHERE g.team_id=$1 AND g.id=$2 RETURNING id`, g.TeamID, g.GameID, kind, key, data).Scan(&id)
	// Vacancies and booking thresholds are visible only in the Mini App.
	if err != nil || kind == "NO_CAPTAIN" || kind == "BOOK_NOW" {
		return err
	}
	// The sender resolves the current captain and lineup by task ID at send
	// time, so a transfer does not require another notification.
	return g.enqueue(ctx, tx, kind, key, map[string]string{"taskId": id})
}
