// Package booking records manual venue responses and captain decisions.
// Callers authorize the actor and run each command in the game's transaction.
package booking

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/LedLimon/quizzy/backend/internal/roster"
)

type Actor struct {
	TeamID, MemberID, UserID string
	TeamWide                 bool
}

type Change struct {
	Version            int64  `json:"expectedVersion"`
	Status             string `json:"status"`
	Seats              *int   `json:"confirmedSeats"`
	AcceptBelowMinimum bool   `json:"acceptBelowMinimum"`
}

// Set is called with the published game locked and the version checked.
// Reducing the venue's offer must never rewrite the desired capacity or
// cancel registrations. Reopening claims vacancies before releasing the lock.
func Set(ctx context.Context, tx pgx.Tx, a Actor, gameID string, c Change, now time.Time) error {
	_, err := tx.Exec(ctx, `
		UPDATE game SET booking_status=$3, confirmed_seats=$4, prebooked=false, booking_updated_by=$5,
			booking_updated_at=$6, updated_at=$6, version=version+1
		WHERE team_id=$1 AND id=$2`, a.TeamID, gameID, c.Status, c.Seats, a.MemberID, now)
	if err != nil {
		return err
	}
	if err := roster.ReconcileBooking(ctx, tx, a.TeamID, gameID); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO audit_log(team_id, actor_id, action, entity_type, entity_id, changes, created_at)
		VALUES ($1,$2,'BOOKING_CHANGED','GAME',$3,$4,$5)`, a.TeamID, a.UserID, gameID, map[string]any{
		"version": c.Version + 1, "status": c.Status, "confirmedSeats": c.Seats,
		"acceptBelowMinimum": c.AcceptBelowMinimum,
	}, now)
	return err
}
