package roster

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// ReconcileSettings runs after the caller has locked and updated one published
// game. A failure rolls back the edit, promotions and booking task together.
// The caller owns the game version, audit and single pin refresh for this edit.
func ReconcileSettings(ctx context.Context, tx pgx.Tx, teamID, gameID string, previousMinimum int) error {
	g := game{}
	err := tx.QueryRow(ctx, `
		SELECT team_id, id, capacity, min_to_book, waitlist_enabled, booking_status, confirmed_seats
		FROM game WHERE team_id=$1 AND id=$2 AND status='PUBLISHED' AND roster_frozen_at IS NULL
		FOR UPDATE`, teamID, gameID).Scan(&g.TeamID, &g.GameID, &g.capacity, &g.minimum,
		&g.waitlist, &g.BookingStatus, &g.seats)
	if err != nil {
		return lookup(err)
	}
	if err := g.counts(ctx, tx); err != nil {
		return err
	}
	if g.capacity < g.Roster.MainCount {
		return ErrCapacity
	}
	if !g.waitlist && g.Roster.WaitingCount > 0 {
		return ErrWaitlistNotEmpty
	}
	before := g.Roster.MainCount
	g.Roster.Capacity = g.effectiveCapacity()
	if err := g.promote(ctx, tx); err != nil {
		return err
	}
	if len(g.promoted) > 0 {
		if _, err := tx.Exec(ctx, `UPDATE game SET roster_version=roster_version+1
			WHERE team_id=$1 AND id=$2`, teamID, gameID); err != nil {
			return err
		}
		if err := g.enqueuePromotions(ctx, tx); err != nil {
			return err
		}
		g.Roster.MainCount += len(g.promoted)
	}
	return g.threshold(ctx, tx, before, previousMinimum)
}
