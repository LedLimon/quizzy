// Package queue applies roster changes and their transactional effects under
// the game lock. Both authenticated commands and membership changes use it.
package queue

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/LedLimon/quizzy/backend/internal/delivery"
	"github.com/LedLimon/quizzy/backend/internal/roster/availability"
)

type Registration struct {
	ID       string `json:"registrationId"`
	Status   string `json:"status"`
	Position *int   `json:"position"`
}

type Counts = availability.Counts

type RosterResult struct {
	TeamID        string        `json:"teamId"`
	GameID        string        `json:"gameId"`
	Registration  *Registration `json:"registration,omitempty"` // absent for ChangeLimits
	Roster        Counts        `json:"roster"`
	BookingStatus string        `json:"bookingStatus"`
	RosterVersion int64         `json:"rosterVersion"`
	Message       string        `json:"message"`
}

type Game struct {
	RosterResult
	Status            string
	StartsAt          time.Time
	BookingDeadlineAt *time.Time
	Frozen, Waitlist  bool
	Prebooked         bool
	PrebookingChecked bool
	Minimum, Capacity int
	Seats             *int
	OrganizerLimit    *int
	NextSeq, Version  int64
	Action, Reason    string
	OfferID           string // stable hold resolved by this command
	acceptedOffer     string // button version to edit after acceptance
	held              int    // subset of WAITLIST, never part of MainCount
	offered           []offer
	promoted          []promotion
}

func (g *Game) PromotionCount() int { return len(g.promoted) }

func (g *Game) Allocated() bool { return len(g.promoted)+len(g.offered) > 0 }

func (g *Game) OccupiedSeats() int { return g.Roster.MainCount + g.held }

func (g *Game) EffectiveCapacity() int {
	return availability.Limit(g.Capacity, g.BookingStatus, g.Seats)
}

func Lock(ctx context.Context, tx pgx.Tx, teamID, gameID string) (Game, error) {
	var g Game
	err := tx.QueryRow(ctx, `
		SELECT team_id, id, status, starts_at, roster_frozen_at IS NOT NULL,
			booking_status, prebooked, prebooking_checked, confirmed_seats, min_to_book,
			capacity, organizer_limit, waitlist_enabled, next_seq, version, roster_version, booking_deadline_at
		FROM game WHERE team_id=$1 AND id=$2 FOR UPDATE`, teamID, gameID).
		Scan(&g.TeamID, &g.GameID, &g.Status, &g.StartsAt, &g.Frozen,
			&g.BookingStatus, &g.Prebooked, &g.PrebookingChecked, &g.Seats, &g.Minimum, &g.Capacity, &g.OrganizerLimit,
			&g.Waitlist, &g.NextSeq, &g.Version, &g.RosterVersion, &g.BookingDeadlineAt)
	if err != nil {
		return Game{}, err
	}
	g.Roster.Capacity = g.EffectiveCapacity()

	return g, nil
}

func (g *Game) Open(ctx context.Context, tx pgx.Tx) (bool, error) {
	// Use the database clock after acquiring the lock. now() is fixed at
	// transaction start and a queued writer may have waited past kickoff.
	var started bool
	if err := tx.QueryRow(ctx, "SELECT clock_timestamp() >= $1::timestamptz", g.StartsAt).Scan(&started); err != nil {
		return false, err
	}
	return g.Status == "PUBLISHED" && !g.Frozen && !started, nil
}

func (g *Game) Counts(ctx context.Context, tx pgx.Tx) error {
	var main, waiting int
	err := tx.QueryRow(ctx, `
		SELECT count(*) FILTER (WHERE status='MAIN'), count(*) FILTER (WHERE status='WAITLIST'),
			count(seat_offer_id)
		FROM registration WHERE team_id=$1 AND game_id=$2 AND status IN ('MAIN','WAITLIST')`,
		g.TeamID, g.GameID).Scan(&main, &waiting, &g.held)
	if err != nil {
		return err
	}
	// Command callers check kickoff under the lock. JoinCreator projects
	// the same decision for a validated draft about to be published.
	g.Roster = availability.New(g.EffectiveCapacity(), main, waiting, g.BookingStatus != "DECLINED", g.Waitlist)
	return nil
}

// Remove is called only after checking the active registration and the
// caller's right to remove it under the same game lock.
func (g *Game) Remove(ctx context.Context, tx pgx.Tx, id, status, reason string) error {
	if status == "WAITLIST" {
		if err := delivery.CloseSeatOffers(ctx, tx, g.TeamID, g.GameID, &id, reason); err != nil {
			return err
		}
	}
	g.Registration = &Registration{Status: "LEFT"}
	g.Action, g.Reason = "REGISTRATION_LEFT", reason
	err := tx.QueryRow(ctx, `
		UPDATE registration SET status='LEFT', left_at=clock_timestamp(), seat_offer_id=NULL, original_offer_id=NULL, seat_offered_at=NULL
		WHERE team_id=$1 AND game_id=$2 AND id=$3 AND status=$4 RETURNING id`,
		g.TeamID, g.GameID, id, status).Scan(&g.Registration.ID)
	if err != nil {
		return err
	}
	if status == "MAIN" {
		g.Roster.MainCount--
	} else if err := g.Counts(ctx, tx); err != nil {
		// Leaving the queue may have released a held seat.
		return err
	}
	return g.Allocate(ctx, tx)
}
