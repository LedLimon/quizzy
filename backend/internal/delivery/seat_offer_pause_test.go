package delivery_test

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/LedLimon/quizzy/backend/internal/delivery"
	"github.com/LedLimon/quizzy/backend/internal/roster"
)

func TestSeatOfferPause(t *testing.T) {
	f := newReminderClock(t)
	f.clock = time.Now().UTC().Truncate(time.Second)
	game := f.publish(f.clock.Add(4*time.Hour).Format(time.RFC3339), `,"minToBook":1,"capacity":3`)
	join := func(user int, want string) string {
		t.Helper()
		body := f.request(user, "PUT", game+"/registrations/me", "", uuid.NewString(), 200)
		var result roster.RosterResult
		if err := json.Unmarshal([]byte(body), &result); err != nil || result.Registration.Status != want {
			t.Fatalf("join want %s, got %s", want, body)
		}
		return result.Registration.ID
	}
	remove := func(id string) {
		t.Helper()
		f.call("DELETE", game+"/registrations/"+id+"?reason=BY_REQUEST", "", 200)
	}
	join(3, "MAIN")
	leaving := join(7, "MAIN")
	other := join(11, "MAIN")
	first := join(8, "WAITLIST")
	second := join(10, "WAITLIST")
	remove(leaving)
	f.exec("UPDATE delivery_job SET run_at=$1 WHERE kind='SEAT_OFFER'", f.clock.Add(2*time.Minute))
	f.exec(`CREATE TABLE queued AS SELECT id,queue_seq,seat_offer_id,seat_offered_at
		FROM registration WHERE status='WAITLIST'`)
	var offer string
	if err := f.pool.QueryRow(t.Context(), "SELECT seat_offer_id FROM queued WHERE id=$1", first).Scan(&offer); err != nil {
		t.Fatal(err)
	}
	var sent []string
	f.sender.Offer = func(_ context.Context, _ int64, m delivery.OfferMessage) (int64, error) {
		sent = append(sent, m.OfferID)
		return int64(100 + len(sent)), nil
	}
	drain := func(want ...string) {
		t.Helper()
		// At most one invitation can be ready at each step. A fresh worker
		// must see neither duplicate sends nor an immediate retry.
		for i := range 2 {
			worker := f.sender.Worker(f.pool)
			worker.Kind = "SEAT_OFFER"
			if worked, err := worker.RunOnce(t.Context()); err != nil || i == 1 && worked {
				t.Fatalf("worker %d: worked=%v, err=%v", i, worked, err)
			}
		}
		if !slices.Equal(sent, want) {
			t.Fatalf("sent %v, want %v", sent, want)
		}
	}
	f.clock = f.clock.Add(time.Minute)
	drain()
	f.call("PUT", game+"/booking", `{"expectedVersion":2,"status":"DECLINED","confirmedSeats":null}`, 200)
	f.clock = f.clock.Add(time.Minute)
	drain()
	f.check(`SELECT status='PENDING' AND attempts=1 AND lease_until IS NULL AND run_at>$1
		FROM delivery_job WHERE kind='SEAT_OFFER'`, f.clock)
	f.check(`SELECT count(*)=2 FROM queued q JOIN registration r USING(id,queue_seq)
		WHERE r.status='WAITLIST' AND r.seat_offer_id IS NOT DISTINCT FROM q.seat_offer_id
		AND r.seat_offered_at IS NOT DISTINCT FROM q.seat_offered_at`)
	answer := game + "/seat-offers/" + offer + "/answer"
	body := f.request(8, "POST", answer, `{"answer":"ACCEPT"}`, uuid.NewString(), 409)
	expectText(t, body, "SIGNUP_CLOSED")

	f.call("PUT", game+"/booking", `{"expectedVersion":3,"status":"REQUESTED","confirmedSeats":null}`, 200)
	f.check("SELECT run_at<=$1 FROM delivery_job WHERE kind='SEAT_OFFER'", f.clock)
	join(12, "WAITLIST")
	drain(offer)

	// With two holds and one main player, a two-seat booking only
	// covers the first hold. Its invitation has already been delivered.
	remove(other)
	var next string
	if err := f.pool.QueryRow(t.Context(), "SELECT seat_offer_id FROM registration WHERE id=$1", second).Scan(&next); err != nil {
		t.Fatal(err)
	}
	f.call("PUT", game+"/booking", `{"expectedVersion":4,"status":"CONFIRMED","confirmedSeats":2}`, 200)
	drain(offer)
	f.call("PUT", game+"/booking", `{"expectedVersion":5,"status":"DECLINED","confirmedSeats":null}`, 200)
	f.call("PUT", game+"/booking", `{"expectedVersion":6,"status":"CONFIRMED","confirmedSeats":2}`, 200)
	drain(offer)
	f.check("SELECT status='PENDING' AND attempts=1 FROM delivery_job WHERE dedupe_key=$1", "seat-offer:"+next)
	f.call("PUT", game+"/booking", `{"expectedVersion":7,"status":"DECLINED","confirmedSeats":null}`, 200)
	f.request(8, "POST", answer, `{"answer":"DECLINE"}`, uuid.NewString(), 200)
	drain(offer)
	f.call("PUT", game+"/booking", `{"expectedVersion":8,"status":"CONFIRMED","confirmedSeats":2}`, 200)
	drain(offer, next)
	f.check("SELECT count(*)=1 FROM delivery_job WHERE kind='CLOSE_SEAT_OFFER' AND payload->>'offerId'=$1", offer)
}

func TestSeatOfferPauseEndsWithGame(t *testing.T) {
	for _, end := range []string{"kickoff", "cancel"} {
		t.Run(end, func(t *testing.T) {
			f := newReminderClock(t)
			f.clock = time.Now().UTC().Truncate(time.Second)
			start := f.clock.Add(4 * time.Hour)
			game := f.publish(start.Format(time.RFC3339), `,"minToBook":1,"capacity":1`)
			f.call("PUT", game+"/registrations/me", "", 200)
			f.request(8, "PUT", game+"/registrations/me", "", uuid.NewString(), 200)
			f.call("PATCH", game, `{"expectedVersion":2,"confirmedStartsAt":"`+start.Format(time.RFC3339)+`","fields":{"capacity":2}}`, 200)
			f.sender.Offer = func(_ context.Context, _ int64, m delivery.OfferMessage) (int64, error) {
				t.Fatal("unexpected invitation", m)
				return 0, nil
			}
			f.clock = f.clock.Add(time.Minute)
			worker := f.sender.Worker(f.pool)
			worker.Kind = "SEAT_OFFER"
			prepare := worker.Prepare
			worker.Prepare = func(ctx context.Context, j delivery.Job) (delivery.Request, error) {
				// The booking changes after claim, before committing SENDING.
				f.call("PUT", game+"/booking", `{"expectedVersion":3,"status":"DECLINED","confirmedSeats":null}`, 200)
				return prepare(ctx, j)
			}
			if worked, err := worker.RunOnce(t.Context()); !worked || err != nil {
				t.Fatal(worked, err)
			}
			if end == "cancel" {
				f.call("POST", game+"/cancel", `{"expectedVersion":4,"reason":null}`, 200)
			}
			f.clock = start
			worker.Prepare = prepare
			for range 2 {
				if _, err := worker.RunOnce(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			f.check("SELECT status='SUPERSEDED' FROM delivery_job WHERE kind='SEAT_OFFER'")
		})
	}
}
