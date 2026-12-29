package api_test

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/LedLimon/quizzy/backend/internal/games"
	"github.com/LedLimon/quizzy/backend/internal/roster"
)

func TestRegistrationAPILeaveCutoff(t *testing.T) {
	f := managementAPI(t)
	f.start = f.now.Add(61 * time.Minute).Format(time.RFC3339)
	path := f.publish(t, f.captain, north, f.captainID, 1, false)
	me := path + "/registrations/me"
	first := request[roster.RosterResult](t, f.julia, "PUT", me, "")
	request[games.Detail](t, f.captain, "PUT", path+"/booking", `{"expectedVersion":2,"status":"CONFIRMED","confirmedSeats":1}`)
	confirmation := func(id string) string {
		return me + "?registrationId=" + id + "&expectedStatus=MAIN&expectedWarnBeforeLeave=true"
	}
	old := confirmation(first.Registration.ID)
	if left := request[roster.RosterResult](t, f.julia, "DELETE", old, ""); left.Registration.Status != "LEFT" {
		t.Fatal("expected self-service leave at 61 minutes")
	}
	main := request[roster.RosterResult](t, f.julia, "PUT", me, "")
	waiting := request[roster.RosterResult](t, f.peter, "PUT", me, "")
	card := request[games.Detail](t, f.julia, "GET", path, "")
	if !card.Game.Actions.CanLeave || !card.Game.Actions.WarnBeforeLeave {
		t.Fatalf("61 minutes: %+v", card.Game.Actions)
	}
	pending := confirmation(main.Registration.ID)
	for _, minutes := range []int{60, 59} {
		f.exec(t, "UPDATE game SET starts_at=$2 WHERE id=$1", main.GameID, f.now.Add(time.Duration(minutes)*time.Minute))
		checkError(t, gameCall(f.julia, "DELETE", old, uuid.NewString(), ""), 409, "STALE_REGISTRATION")
		w := gameCall(f.julia, "DELETE", pending, uuid.NewString(), "")
		checkError(t, w, 409, "LEAVE_REQUIRES_CAPTAIN")
		if !strings.Contains(w.Body.String(), "До игры час или меньше. Чтобы выписаться, напиши капитану") {
			t.Fatal(w.Body)
		}
		current := request[games.Detail](t, f.julia, "GET", path, "")
		if current.Game.Actions.CanLeave || current.Game.Actions.WarnBeforeLeave ||
			current.Game.RosterVersion != card.Game.RosterVersion || len(current.Lineup.Main) != 1 || len(current.Lineup.Waitlist) != 1 ||
			current.Lineup.Main[0].RegistrationID != main.Registration.ID ||
			current.Lineup.Waitlist[0].RegistrationID != waiting.Registration.ID {
			t.Fatalf("%d minutes: %+v", minutes, current)
		}
		if !request[games.Detail](t, f.peter, "GET", path, "").Game.Actions.CanLeave {
			t.Fatalf("reserve blocked at %d minutes", minutes)
		}
	}
	reserve := me + "?registrationId=" + waiting.Registration.ID + "&expectedStatus=WAITLIST&expectedWarnBeforeLeave=false"
	if left := request[roster.RosterResult](t, f.peter, "DELETE", reserve, ""); left.Roster.WaitingCount != 0 || left.Roster.MainCount != 1 {
		t.Fatalf("reserve leave: %+v", left)
	}
	rejoined := request[roster.RosterResult](t, f.peter, "PUT", me, "")
	remove := path + "/registrations/" + main.Registration.ID + "?reason=BY_REQUEST"
	checkError(t, gameCall(f.julia, "DELETE", remove, uuid.NewString(), ""), 403, "ROLE_REQUIRED")
	removed := request[roster.RosterResult](t, f.captain, "DELETE", remove, "")
	if removed.Registration.Status != "LEFT" || removed.Registration.ID != main.Registration.ID ||
		removed.RosterVersion != rejoined.RosterVersion+1 {
		t.Fatalf("captain removal: %+v", removed)
	}
	f.check(t, "SELECT status='WAITLIST' AND seat_offer_id IS NOT NULL FROM registration WHERE id=$1", rejoined.Registration.ID)
}
