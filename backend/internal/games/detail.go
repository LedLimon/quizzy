package games

import (
	"encoding/json"
	"time"
)

type Detail struct {
	Game       Game            `json:"game"`
	Lineup     Lineup          `json:"lineup"`
	Snapshot   json.RawMessage `json:"snapshot"`
	Management *Management     `json:"management"`
}

type Game struct {
	TeamID             string          `json:"teamId"`
	TeamName           string          `json:"teamName"`
	ID                 string          `json:"gameId"`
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
	Result             json.RawMessage `json:"result"`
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

type Roster struct {
	MainCount    int `json:"mainCount"`
	Capacity     int `json:"capacity"`
	WaitingCount int `json:"waitingCount"`
}

type Actions struct {
	CanJoin         bool `json:"canJoin"`
	CanLeave        bool `json:"canLeave"`
	CanManage       bool `json:"canManage"`
	CanRemind       bool `json:"canRemind"`
	CanCancel       bool `json:"canCancel"`
	WarnBeforeLeave bool `json:"warnBeforeLeave"`
}

type Management struct {
	Capacity          int        `json:"capacity"`
	BookingDeadlineAt *time.Time `json:"bookingDeadlineAt"`
	Reminders         Reminders  `json:"reminders"`
	CatalogEventID    *string    `json:"catalogEventId"`
	BookingUpdatedAt  *time.Time `json:"bookingUpdatedAt"`
	BookingUpdatedBy  *Person    `json:"bookingUpdatedBy"`
}

func (d draft) detail(a actor) Detail {
	lineup := Lineup{Main: []Participant{}, Waitlist: []Participant{}}
	game := Game{
		ID: d.ID, TeamID: a.teamID, TeamName: a.teamName, TimeZone: d.TimeZone, Status: d.Status,
		Conditions: d.Conditions, Captain: d.Captain, BookingStatus: d.BookingStatus,
		Roster:        Roster{MainCount: len(lineup.Main), Capacity: d.Capacity, WaitingCount: len(lineup.Waitlist)},
		RosterVersion: d.RosterVersion, MinToBook: d.MinToBook, WaitlistEnabled: d.WaitlistEnabled,
		Estimate: EstimatePrice(d.Price, len(lineup.Main)), Note: d.Note, Version: d.Version,
		Actions: Actions{CanManage: a.manages(d)},
	}
	result := Detail{Game: game, Lineup: lineup}
	if game.Actions.CanManage {
		result.Management = &Management{Capacity: d.Capacity, BookingDeadlineAt: d.BookingDeadlineAt, Reminders: d.Reminders}
	}
	return result
}
