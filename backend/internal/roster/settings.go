package roster

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/LedLimon/quizzy/backend/internal/roster/queue"
	"github.com/LedLimon/quizzy/backend/internal/teams"
)

var ErrMinimumAboveSeats = errors.New("minimum exceeds confirmed seats")

// ReconcileSettings runs after the caller has locked and updated one published
// game. A failure rolls back the edit, promotions and booking task together.
// The caller owns the game version, audit and single pin refresh for this edit.
func ReconcileSettings(ctx context.Context, tx pgx.Tx, teamID, gameID string, previousMinimum int) error {
	return reconcile(ctx, tx, teamID, gameID, previousMinimum, false)
}

// ReconcileBooking applies the new working limit under the same game lock as
// Join and Leave. A venue response may change tasks even without promotions.
func ReconcileBooking(ctx context.Context, tx pgx.Tx, teamID, gameID string) error {
	return reconcile(ctx, tx, teamID, gameID, 0, true)
}

func reconcile(ctx context.Context, tx pgx.Tx, teamID, gameID string, previousMinimum int, bookingChanged bool) error {
	g, err := queue.Lock(ctx, tx, teamID, gameID)
	if err != nil {
		return lookup(err)
	}
	if g.Status != "PUBLISHED" || g.Frozen {
		return teams.ErrNotFound
	}
	if err := g.Counts(ctx, tx); err != nil {
		return err
	}
	if g.Capacity < g.Roster.MainCount {
		return ErrCapacity
	}
	if !g.Waitlist && g.Roster.WaitingCount > 0 {
		return ErrWaitlistNotEmpty
	}
	before := g.Roster.MainCount
	if !bookingChanged && g.Minimum != previousMinimum && g.Minimum > g.Roster.Capacity {
		return ErrMinimumAboveSeats
	}
	if err := g.Promote(ctx, tx); err != nil {
		return err
	}
	if g.PromotionCount() > 0 {
		if _, err := tx.Exec(ctx, `UPDATE game SET roster_version=roster_version+1
			WHERE team_id=$1 AND id=$2`, teamID, gameID); err != nil {
			return err
		}
		if err := g.EnqueuePromotions(ctx, tx); err != nil {
			return err
		}
		g.Roster.MainCount += g.PromotionCount()
	}
	if bookingChanged {
		if _, err := tx.Exec(ctx, `UPDATE captain_task SET status='DONE', version=version+1, updated_at=clock_timestamp()
			WHERE team_id=$1 AND game_id=$2 AND kind IN ('CHECK_BOOKING','BOOKING_DEADLINE') AND status='OPEN'`, teamID, gameID); err != nil {
			return err
		}
		return g.BookingTasks(ctx, tx, true)
	}
	return g.Threshold(ctx, tx, before, previousMinimum)
}
