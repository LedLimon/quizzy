package games

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/LedLimon/quizzy/backend/internal/roster/availability"
)

type Detail struct {
	Game       Game        `json:"game"`
	Lineup     *Lineup     `json:"lineup"`
	Snapshot   *Snapshot   `json:"snapshot"`
	Management *Management `json:"management"`
}

// Snapshot is the public part of the frozen game. LEFT registrations stay
// in registration and never appear in either of the two public lists.
type Snapshot struct {
	FrozenAt time.Time `json:"frozenAt"`
	Captain  *Person   `json:"captain"`
	Lineup   Lineup    `json:"lineup"`
}

type gameSnapshot struct {
	Snapshot
	TeamName       string     `json:"teamName"`
	Conditions     Conditions `json:"conditions"`
	BookingStatus  string     `json:"bookingStatus"`
	ConfirmedSeats *int       `json:"confirmedSeats"`
	Capacity       int        `json:"capacity"`
}

type Game struct {
	TeamID             string          `json:"teamId"`
	TeamName           string          `json:"teamName"`
	ID                 string          `json:"gameId"`
	City               *string         `json:"city,omitempty"`
	TimeZone           string          `json:"timeZone"`
	Status             string          `json:"status"`
	Conditions         Conditions      `json:"conditions"`
	Captain            *Person         `json:"captain"`
	BookingStatus      string          `json:"bookingStatus"`
	ConfirmedSeats     *int            `json:"confirmedSeats"`
	BookingAtRisk      bool            `json:"bookingAtRisk"`
	Roster             Roster          `json:"roster"`
	RosterVersion      int64           `json:"rosterVersion"`
	MinToBook          int             `json:"minToBook"`
	WaitlistEnabled    bool            `json:"waitlistEnabled"`
	Estimate           *Estimate       `json:"estimate"`
	Note               *string         `json:"note"`
	MyRegistration     json.RawMessage `json:"myRegistration"`
	Actions            Actions         `json:"actions"`
	Version            int64           `json:"version"`
	ArchivedAt         *time.Time      `json:"archivedAt"`
	CancellationReason *string         `json:"cancellationReason"`
	Result             *Result         `json:"result"`
	CanEditResult      bool            `json:"canEditResult"`
}

type Person struct {
	MemberID    string `json:"memberId"`
	DisplayName string `json:"displayName"`
}

type Participant struct {
	RegistrationID string  `json:"registrationId"`
	MemberID       *string `json:"memberId"`
	DisplayName    string  `json:"displayName"`
}

type Lineup struct {
	Main     []Participant `json:"main"`
	Waitlist []Participant `json:"waitlist"`
}

type Roster = availability.Counts

type Actions struct {
	CanJoin         bool `json:"canJoin"`
	CanLeave        bool `json:"canLeave"`
	CanManage       bool `json:"canManage"`
	CanRemind       bool `json:"canRemind"`
	CanCancel       bool `json:"canCancel"`
	WarnBeforeLeave bool `json:"warnBeforeLeave"`
}

type Management struct {
	InactiveCreator   bool       `json:"inactiveCreator,omitempty"`
	Capacity          int        `json:"capacity"`
	Prebooked         bool       `json:"prebooked"`
	BookingDeadlineAt *time.Time `json:"bookingDeadlineAt"`
	Reminders         Reminders  `json:"reminders"`
	CatalogEventID    *string    `json:"catalogEventId"`
	BookingUpdatedAt  *time.Time `json:"bookingUpdatedAt"`
	BookingUpdatedBy  *Person    `json:"bookingUpdatedBy"`
}

func (d draft) managedDetail(ctx context.Context, tx pgx.Tx, a actor, now time.Time) (Detail, error) {
	detail := d.detail(a)
	if d.Status == "PUBLISHED" {
		entry := scheduledGame{draft: d}
		lineups, err := scheduleLineups(ctx, tx, a.teamID, []scheduledGame{entry})
		if err != nil {
			return Detail{}, err
		}
		lineup := lineups[d.ID]
		detail.Game, _ = entry.scheduleEntry(a, lineup, now)
		detail.Lineup.Main = append(detail.Lineup.Main, lineup.Main...)
		detail.Lineup.Waitlist = append(detail.Lineup.Waitlist, lineup.Waitlist...)
	}
	if m := detail.Management; m != nil {
		var id, name *string
		err := tx.QueryRow(ctx, `SELECT g.prebooked, g.booking_updated_at, b.id, b.display_name, `+inactiveCreator+`
			FROM game g LEFT JOIN team_member b ON b.team_id=g.team_id AND b.id=g.booking_updated_by
			WHERE g.team_id=$1 AND g.id=$2`, a.teamID, d.ID).Scan(&m.Prebooked, &m.BookingUpdatedAt, &id, &name, &m.InactiveCreator)
		if err != nil {
			return Detail{}, err
		}
		if id != nil {
			m.BookingUpdatedBy = &Person{MemberID: *id, DisplayName: *name}
		}
	}
	return detail, nil
}

func (d draft) detail(a actor) Detail {
	lineup := Lineup{Main: []Participant{}, Waitlist: []Participant{}}
	capacity := availability.Limit(d.Capacity, d.BookingStatus, d.ConfirmedSeats)
	game := Game{
		ID: d.ID, TeamID: a.teamID, TeamName: a.teamName, TimeZone: d.TimeZone, City: d.City, Status: d.Status,
		Conditions: d.Conditions, Captain: d.Captain, BookingStatus: d.BookingStatus,
		ConfirmedSeats: d.ConfirmedSeats,
		Roster:         Roster{Capacity: capacity},
		RosterVersion:  d.RosterVersion, MinToBook: d.MinToBook, WaitlistEnabled: d.WaitlistEnabled,
		Estimate: EstimatePrice(d.Price, len(lineup.Main)), Note: d.Note, Version: d.Version,
		Actions: Actions{CanManage: a.manages(d)},
	}
	result := Detail{Game: game, Lineup: &lineup}
	if game.Actions.CanManage {
		result.Management = &Management{Capacity: d.Capacity, BookingDeadlineAt: d.BookingDeadlineAt, Reminders: d.Reminders, CatalogEventID: d.CatalogEventID}
	}
	return result
}
