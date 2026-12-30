package delivery_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/LedLimon/quizzy/backend/internal/delivery"
	"github.com/LedLimon/quizzy/backend/internal/games"
	"github.com/LedLimon/quizzy/backend/internal/roster"
	"github.com/LedLimon/quizzy/backend/internal/testutil"
)

func TestAvailability(t *testing.T) {
	f := newReminderClock(t)
	f.sender.Offer = func(_ context.Context, _ int64, message delivery.OfferMessage) (int64, error) {
		t.Fatalf("unexpected invitation during reminder: %s", message.Text)
		return 0, nil
	}
	f.clock = time.Now().UTC().Truncate(time.Second)
	path := f.publish(f.clock.Add(4*time.Hour).Format(time.RFC3339),
		`,"minToBook":2,"capacity":2,"price":{"unit":"PER_TEAM","amountKopecks":60000,"extra":null,"sourceText":null},
		"reminders":{"localTime":null,"dayBefore":false,"twoHoursBefore":false}`)
	// Drain the late-publication check before measuring manual reminders.
	expectText(t, f.tick(f.clock.Format(time.RFC3339), 1), "Проверь бронь")
	join := func(user int, want string) roster.RosterResult {
		t.Helper()
		body := f.request(user, "PUT", path+"/registrations/me", "", uuid.NewString(), 200)
		var result roster.RosterResult
		if err := json.Unmarshal([]byte(body), &result); err != nil || result.Registration.Status != want {
			t.Fatalf("JOIN want %s, got %s", want, body)
		}
		return result
	}
	var publication string
	if err := f.pool.QueryRow(t.Context(), "SELECT publication_id FROM game").Scan(&publication); err != nil {
		t.Fatal(err)
	}
	check := func(change roster.RosterResult, main, waiting, free int) {
		t.Helper()
		var detail games.Detail
		body := f.request(12, "GET", path, "", "", 200)
		if err := json.Unmarshal([]byte(body), &detail); err != nil {
			t.Fatal(err)
		}
		want := roster.Counts{MainCount: main, Capacity: 2, WaitingCount: waiting, AvailableSeats: free, CanWaitlist: free == 0}
		if change.Roster != want || detail.Game.Roster != want || !detail.Game.Actions.CanJoin {
			t.Fatalf("want %+v, mutation %+v, card %s", want, change.Roster, body)
		}
		if main > 0 {
			price := detail.Game.Estimate
			if price == nil || price.GamePerPersonKopecks == nil || *price.GamePerPersonKopecks != 60000/int64(main) {
				t.Fatalf("price for %d players: %s", main, body)
			}
		}
		f.check("SELECT EXISTS(SELECT FROM captain_task WHERE kind='BOOK_NOW' AND status='OPEN')=$1", main >= 2)
		pin, err := f.games.RenderPin(t.Context(), testutil.North, &publication)
		if err != nil {
			t.Fatal(err)
		}
		button := "Записаться"
		if free == 0 {
			button = "В резерв"
		}
		if len(pin.Cards) != 1 || !slices.Contains(pin.Cards[0].Buttons, button) {
			t.Fatalf("want %q, got %+v", button, pin.Cards)
		}
		if main < 2 {
			expectText(t, pin.PreviewText, fmt.Sprintf("Свободных мест · %d", free))
		}
	}
	remove := func(r roster.RosterResult) roster.RosterResult {
		t.Helper()
		var result roster.RosterResult
		body := f.call("DELETE", path+"/registrations/"+r.Registration.ID+"?reason=BY_REQUEST", "", 200)
		if err := json.Unmarshal([]byte(body), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	answer := func(user int, action string) roster.RosterResult {
		t.Helper()
		var list struct{ Items []roster.SeatOffer }
		body := f.request(user, "GET", path+"/seat-offers", "", "", 200)
		if err := json.Unmarshal([]byte(body), &list); err != nil || len(list.Items) != 1 {
			t.Fatal(body)
		}
		var result roster.RosterResult
		body = f.request(user, "POST", path+"/seat-offers/"+list.Items[0].OfferID+"/answer",
			`{"answer":"`+action+`"}`, uuid.NewString(), 200)
		if err := json.Unmarshal([]byte(body), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	remind := func(free int) {
		t.Helper()
		// Isolate the manual reminder from the queued invitation.
		f.exec("UPDATE delivery_job SET run_at=$1 WHERE kind='SEAT_OFFER'", f.clock.Add(time.Hour))
		f.call("POST", path+"/reminders", "", 202)
		body := f.tick(f.clock.Add(time.Minute).Format(time.RFC3339), 1)
		expectText(t, body, fmt.Sprintf("Свободных мест: %d", free))
		if strings.Count(body, "tg://user") != 1 {
			t.Fatal(body)
		}
	}
	first := join(3, "MAIN")
	check(first, 1, 0, 1)
	leaving := join(7, "MAIN")
	join(8, "WAITLIST")
	check(remove(leaving), 1, 1, 0)
	f.check("SELECT count(seat_offer_id)=1 FROM registration")
	remind(0)
	check(join(10, "WAITLIST"), 1, 2, 0)
	check(remove(first), 0, 2, 0)
	f.check("SELECT count(seat_offer_id)=2 FROM registration")
	check(answer(8, "DECLINE"), 0, 1, 1)
	check(answer(10, "ACCEPT"), 1, 0, 1)
	remind(1)
	check(join(11, "MAIN"), 2, 0, 0)
}
