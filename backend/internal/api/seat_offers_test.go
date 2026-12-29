package api_test

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/LedLimon/quizzy/backend/internal/games"
	"github.com/LedLimon/quizzy/backend/internal/roster"
)

func TestRegistrationAPISeatOffers(t *testing.T) {
	f := managementAPI(t)
	f.start = f.now.Add(45 * time.Minute).Format(time.RFC3339)
	game := f.publish(t, f.captain, north, f.juliaID, 1, false)
	reg, path := game+"/registrations", game+"/seat-offers"
	first := request[roster.RosterResult](t, f.captain, "PUT", reg+"/me", "")
	waiting := request[roster.RosterResult](t, f.peter, "PUT", reg+"/me", "")
	guest := request[roster.RosterResult](t, f.julia, "POST", reg, `{"guestName":"Саша"}`)
	request[roster.RosterResult](t, f.julia, "DELETE", reg+"/"+first.Registration.ID+"?reason=BY_REQUEST", "")
	type list struct {
		Items []roster.SeatOffer
	}
	offers := request[list](t, f.julia, "GET", path, "").Items
	if len(offers) != 1 || offers[0].RegistrationID != waiting.Registration.ID || offers[0].OfferID == "" ||
		offers[0].CanRespond || !offers[0].CanPass {
		t.Fatalf("captain view: %+v", offers)
	}
	player := request[list](t, f.peter, "GET", path, "").Items
	if len(player) != 1 || !player[0].CanRespond || player[0].CanPass {
		t.Fatalf("player view: %+v", player)
	}
	target := path + "/" + offers[0].OfferID
	answer := target + "/answer"
	accept := `{"answer":"ACCEPT"}`
	checkError(t, gameCall(f.julia, "POST", answer, uuid.NewString(), accept), 403, "ROLE_REQUIRED")
	checkError(t, gameCall(f.peter, "POST", target+"/pass", uuid.NewString(), ""), 403, "ROLE_REQUIRED")
	checkError(t, gameCall(f.julia, "POST", target+"/pass", uuid.NewString(), accept), 422, "VALIDATION_ERROR")
	noCSRF := f.peter
	noCSRF.csrf = ""
	checkError(t, gameCall(noCSRF, "POST", answer, uuid.NewString(), accept), 403, "INVALID_CSRF")
	checkError(t, gameCall(f.captain, "GET", strings.Replace(path, north, bridges, 1), "", ""), 404, "NOT_FOUND")
	for _, invalid := range []string{"", `{"answer":"PASS"}`, `{"answer":"ACCEPT","memberId":"other"}`} {
		checkError(t, gameCall(f.peter, "POST", answer, uuid.NewString(), invalid), 422, "VALIDATION_ERROR")
	}
	passed := request[roster.RosterResult](t, f.julia, "POST", target+"/pass", "")
	if passed.Registration.Status != "LEFT" || passed.Roster.WaitingCount != 1 {
		t.Fatalf("pass: %+v", passed)
	}
	checkError(t, gameCall(f.peter, "POST", answer, uuid.NewString(), accept), 409, "STALE_OFFER")
	if items := request[list](t, f.peter, "GET", path, "").Items; items == nil || len(items) != 0 {
		t.Fatalf("unrelated player saw offers: %+v", items)
	}
	next := request[list](t, f.julia, "GET", path, "").Items
	if len(next) != 1 || next[0].RegistrationID != guest.Registration.ID || !next[0].CanRespond {
		t.Fatalf("guest offer: %+v", next)
	}
	answer = path + "/" + next[0].OfferID + "/answer"
	checkError(t, gameCall(f.captain, "POST", answer, uuid.NewString(), accept), 403, "ROLE_REQUIRED")
	request[games.Detail](t, f.julia, "PATCH", game, f.edit(2, `"captainId":"`+f.peterID+`"`))
	checkError(t, gameCall(f.julia, "POST", answer, uuid.NewString(), accept), 403, "ROLE_REQUIRED")
	checkError(t, gameCall(f.julia, "POST", path+"/"+next[0].OfferID+"/pass", uuid.NewString(), ""), 403, "ROLE_REQUIRED")
	current := request[list](t, f.peter, "GET", path, "").Items
	if len(current) != 1 || current[0].OfferID != next[0].OfferID || !current[0].CanAccept || !current[0].CanPass {
		t.Fatalf("transfer: %+v", current)
	}
	key := uuid.NewString()
	got := gameCall(f.peter, "POST", answer, key, accept)
	if got.Code != 200 || got.Body.String() != gameCall(f.peter, "POST", answer, key, accept).Body.String() {
		t.Fatalf("accept/replay: %d %s", got.Code, got.Body)
	}
	checkError(t, gameCall(f.peter, "POST", answer, key, `{"answer":"DECLINE"}`), 409, "IDEMPOTENCY_CONFLICT")
	f.check(t, "SELECT status='MAIN' AND seat_offer_id IS NULL FROM registration WHERE id=$1", guest.Registration.ID)
}
