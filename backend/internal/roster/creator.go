package roster

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// CreatorSeat is the projected change to a preview. It has no registration ID
// because only confirmation may create a registration.
type CreatorSeat struct {
	DisplayName string
	Status      string
	Promotions  int
}

// JoinCreator applies the stored opt-in, never the publisher's or captain's
// identity. The caller validates kickoff and owns the locked draft, publication
// and single pin refresh for the batch. Preview uses a snapshot and writes nothing.
func JoinCreator(ctx context.Context, tx pgx.Tx, teamID, gameID string, preview bool) (*CreatorSeat, error) {
	var g game
	var userID, name string
	err := tx.QueryRow(ctx, `
		SELECT g.team_id, g.id, g.booking_status, g.confirmed_seats, g.min_to_book,
			g.capacity, g.waitlist_enabled, g.next_seq, g.version, g.roster_version,
			m.id, m.user_id, m.display_name
		FROM game g JOIN team_member m ON m.team_id=g.team_id AND m.id=g.join_creator_id AND m.active
		WHERE g.team_id=$1 AND g.id=$2 AND g.status='DRAFT' AND g.roster_frozen_at IS NULL
		FOR SHARE OF m`, teamID, gameID).Scan(&g.TeamID, &g.GameID, &g.BookingStatus, &g.Seats, &g.Minimum,
		&g.Capacity, &g.Waitlist, &g.NextSeq, &g.Version, &g.RosterVersion, &g.memberID, &userID, &name)
	if err != nil {
		return nil, lookup(err)
	}
	g.Roster.Capacity = g.EffectiveCapacity()
	if err := g.Counts(ctx, tx); err != nil {
		return nil, err
	}
	before := g.Roster
	if err := g.join(ctx, tx, nil, preview); err != nil {
		return nil, err
	}
	if preview && g.Registration.ID == "" {
		return &CreatorSeat{DisplayName: name, Status: g.Registration.Status,
			Promotions: min(before.WaitingCount, before.Capacity-before.MainCount)}, nil
	}
	if g.Action == "" {
		return nil, nil // already registered
	}
	return nil, g.SaveRoster(ctx, tx, userID, before)
}
