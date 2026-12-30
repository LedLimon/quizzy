package api_test

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/LedLimon/quizzy/backend/internal/games"
	"github.com/LedLimon/quizzy/backend/internal/roster"
)

func TestAvailableFilterMatchesJoin(t *testing.T) {
	f := managementAPI(t)
	f.start = f.now.Add(4 * time.Hour).Format(time.RFC3339)
	path := f.publish(t, f.captain, north, f.captainID, 2, false)
	reg := path + "/registrations"
	type page struct{ Items []games.Game }
	check := func(free int, reserve bool) {
		t.Helper()
		card := request[games.Detail](t, f.admin, "GET", path, "").Game
		list := request[page](t, f.admin, "GET", "/api/v1/games", "")
		filtered := request[page](t, f.admin, "GET", "/api/v1/games?available=true", "")
		if card.Roster.AvailableSeats != free || card.Roster.CanWaitlist != reserve ||
			card.Actions.CanJoin != (free > 0 || reserve) || len(list.Items) != 1 || list.Items[0].Roster != card.Roster ||
			(len(filtered.Items) == 1) != (free > 0) {
			t.Fatalf("want free=%d reserve=%t, card=%+v, schedule=%+v, available=%+v", free, reserve, card, list, filtered)
		}
	}
	first := request[roster.RosterResult](t, f.julia, "PUT", reg+"/me", "")
	request[roster.RosterResult](t, f.peter, "PUT", reg+"/me", "")
	waiter := request[roster.RosterResult](t, f.captain, "PUT", reg+"/me", "")
	request[roster.RosterResult](t, f.captain, "DELETE", reg+"/"+first.Registration.ID+"?reason=BY_REQUEST", "")
	check(0, true)
	queued := request[roster.RosterResult](t, f.admin, "PUT", reg+"/me", "")
	if queued.Registration.Status != "WAITLIST" {
		t.Fatal(queued)
	}
	request[roster.RosterResult](t, f.captain, "DELETE", reg+"/"+queued.Registration.ID+"?reason=BY_REQUEST", "")
	request[roster.RosterResult](t, f.captain, "DELETE", reg+"/"+waiter.Registration.ID+"?reason=BY_REQUEST", "")
	check(1, false)
	request[games.Detail](t, f.captain, "PUT", path+"/booking", `{"expectedVersion":2,"status":"CONFIRMED","confirmedSeats":1}`)
	check(0, true)
	request[games.Detail](t, f.captain, "PUT", path+"/booking", `{"expectedVersion":3,"status":"DECLINED","confirmedSeats":null}`)
	check(0, false)
	checkError(t, gameCall(f.admin, "PUT", reg+"/me", uuid.NewString(), ""), 409, "SIGNUP_CLOSED")
	request[games.Detail](t, f.captain, "PUT", path+"/booking", `{"expectedVersion":4,"status":"REQUESTED","confirmedSeats":null}`)
	request[games.Detail](t, f.captain, "PATCH", path, f.edit(5, `"waitlistEnabled":false`))
	check(1, false)
	if joined := request[roster.RosterResult](t, f.julia, "PUT", reg+"/me", ""); joined.Registration.Status != "MAIN" {
		t.Fatal(joined)
	}
	check(0, false)
	checkError(t, gameCall(f.admin, "PUT", reg+"/me", uuid.NewString(), ""), 409, "GAME_FULL")
}
