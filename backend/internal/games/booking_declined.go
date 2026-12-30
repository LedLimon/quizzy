package games

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// ReconcileBooking opens one task per refusal and closes it on reopening.
// Its ID survives roster edits and captain transfers, unlike the game version.
func (d draft) notifyDecline(ctx context.Context, tx pgx.Tx, now time.Time) error {
	var taskID string
	if err := tx.QueryRow(ctx, `SELECT id FROM captain_task
		WHERE team_id=$1 AND game_id=$2 AND kind='BOOKING_DECLINED' AND status='OPEN'`,
		d.TeamID, d.ID).Scan(&taskID); err != nil {
		return err
	}
	return d.enqueueEvent(ctx, tx, "BOOKING_DECLINED_TEAM", now, map[string]string{"taskId": taskID})
}
