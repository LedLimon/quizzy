// Package availability describes what a new registration would receive.
// It is independent of the current player's permissions and registration.
package availability

type Counts struct {
	MainCount      int  `json:"mainCount"`
	Capacity       int  `json:"capacity"`
	WaitingCount   int  `json:"waitingCount"`
	AvailableSeats int  `json:"availableSeats"`
	CanWaitlist    bool `json:"canWaitlist"`
}

func Limit(capacity int, booking string, confirmed *int) int {
	if booking == "CONFIRMED" && confirmed != nil {
		return min(capacity, *confirmed)
	}
	return capacity
}

// Each earlier waiter has a claim. A held seat belongs to a WAITLIST
// registration, so subtracting offers separately would count it twice.
func New(capacity, main, waiting int, open, waitlist bool) Counts {
	c := Counts{Capacity: capacity, MainCount: main, WaitingCount: waiting}
	if open {
		c.AvailableSeats = max(0, capacity-main-waiting)
		c.CanWaitlist = c.AvailableSeats == 0 && waitlist
	}
	return c
}

// SeatsSQL is the equivalent for a future, unfrozen published game g.
// Filter before LIMIT and count all claims even when a reminder omits
// the waitlist from its recipients.
const SeatsSQL = `CASE WHEN g.booking_status='DECLINED' THEN 0 ELSE greatest(0,
	CASE WHEN g.booking_status='CONFIRMED' THEN least(g.capacity,g.confirmed_seats) ELSE g.capacity END
	- (SELECT count(*) FROM registration r WHERE r.team_id=g.team_id AND r.game_id=g.id
		AND r.status IN ('MAIN','WAITLIST'))) END`
