package booking_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/LedLimon/quizzy/backend/internal/games"
)

func TestThresholdLateReopening(t *testing.T) {
	f := setup(t)
	id := f.publish(t, 4)
	start := time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339)
	f.patch(t, id, fmt.Sprintf(`"startsAt":%q,"price":{"unit":"PER_TEAM","amountKopecks":210000,"extra":null,"sourceText":null}`, start), 200)
	first := f.join(t, id, 7)
	for _, player := range []int{8, 10, 11, 12, 13, 14} {
		f.join(t, id, player)
	}
	f.set(t, id, 3, "DECLINED", "null")
	f.leave(t, id, 7, first)
	f.closed(t, id)
	f.patch(t, id, `"capacity":6`, 200)
	f.check(t, id, `SELECT count(seat_offer_id)=0 AND count(promoted_at)=0 FROM registration WHERE game_id=$1`)
	// Only the confirmed fourth seat is available. The offer must not
	// satisfy the minimum or change the price for the three players.
	d := f.set(t, id, 5, "CONFIRMED", "4")
	if d.Game.Roster != (games.Roster{MainCount: 3, Capacity: 4, WaitingCount: 3, CanWaitlist: true}) ||
		d.Game.RosterVersion != 9 || d.Game.Estimate == nil || d.Game.Estimate.GamePerPersonKopecks == nil ||
		*d.Game.Estimate.GamePerPersonKopecks != 70000 {
		t.Fatalf("reopened roster: %+v", d.Game)
	}
	f.task(t, id, "LOW_ROSTER")
	f.check(t, id, `SELECT count(seat_offer_id)=1 AND min(queue_seq) FILTER (WHERE seat_offer_id IS NOT NULL)=5
		FROM registration WHERE game_id=$1`)
	f.patch(t, id, `"waitlistEnabled":false`, 409)
	f.set(t, id, 6, "REQUESTED", "null")
	f.check(t, id, `SELECT count(seat_offer_id)=3 AND count(promoted_at)=0 FROM registration WHERE game_id=$1`)
	if f.join(t, id, 15).Status != "WAITLIST" {
		t.Fatal("newcomer took a held seat")
	}
	d = f.patch(t, id, `"capacity":7`, 200)
	if d.Game.RosterVersion != 12 || len(d.Lineup.Main) != 3 || len(d.Lineup.Waitlist) != 4 {
		t.Fatalf("settings changed the lineup: %+v", d.Game)
	}
	f.check(t, id, `SELECT count(seat_offer_id)=4 AND count(promoted_at)=0
		AND NOT EXISTS (SELECT FROM delivery_job WHERE game_id=$1 AND kind='PROMOTED')
		FROM registration WHERE game_id=$1`)
}
