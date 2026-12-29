package booking_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/LedLimon/quizzy/backend/internal/games"
)

func TestPrebookedRoster(t *testing.T) {
	f := setup(t)
	var draft games.Detail
	start := time.Now().Add(48 * time.Hour).UTC().Format(time.RFC3339)
	f.call(t, "POST", team+"/games", fmt.Sprintf(`{"fields":{"title":"Квиз","startsAt":%q,"format":"ONLINE",
		"instructions":"Встреча в чате","minToBook":4,"capacity":8,"waitlistEnabled":true,
		"bookingStatus":"CONFIRMED","confirmedSeats":6},"joinCreator":false}`, start), 201, &draft)
	id := draft.Game.ID
	batch := `"drafts":[{"gameId":"` + id + `","expectedVersion":1}]`
	var p games.Preview
	f.call(t, "POST", team+"/schedule/preview", "{"+batch+"}", 200, &p)
	if !strings.Contains(p.PinText, "Бронь подтверждена\nСостав 0/6") {
		t.Fatal(p.PinText)
	}
	f.check(t, id, `SELECT NOT EXISTS(SELECT FROM captain_task WHERE game_id=$1)
		AND NOT EXISTS(SELECT FROM delivery_job)`)
	f.call(t, "POST", team+"/schedule/publish", "{"+batch+`,"expectedPreviewVersion":"`+p.PreviewVersion+`"}`, 200, nil)
	for _, player := range []int{7, 8, 10, 11, 12, 13} {
		if r := f.join(t, id, player); r.Status != "MAIN" {
			t.Fatalf("expected a main seat, got %+v", r)
		}
	}
	if r := f.join(t, id, 14); r.Status != "WAITLIST" || r.Position == nil || *r.Position != 1 {
		t.Fatalf("seventh player: %+v", r)
	}
	f.check(t, id, `SELECT threshold_cycle=0 AND NOT EXISTS(SELECT FROM captain_task WHERE game_id=$1)
		AND NOT EXISTS(SELECT FROM delivery_job WHERE game_id=$1 AND kind='BOOK_NOW') FROM game WHERE id=$1`)
	f.patch(t, id, `"confirmedSeats":8`, 422)
	if d := f.detail(t, id); !d.Management.Prebooked || d.Management.Capacity != 8 || d.Game.Roster.Capacity != 6 {
		t.Fatalf("lost initial booking: %+v", d)
	}
	if d := f.set(t, id, 2, "CONFIRMED", "8"); d.Management.Prebooked || d.Game.Roster.Capacity != 8 {
		t.Fatalf("late confirmation: %+v", d)
	}
}
