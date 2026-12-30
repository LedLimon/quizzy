package games_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/LedLimon/quizzy/backend/internal/delivery"
	"github.com/LedLimon/quizzy/backend/internal/testutil"
)

func TestSeatOfferLifecycle(t *testing.T) {
	s := setupGames(t)
	ctx := t.Context()
	first := createGame(t, s, command(draftBody)).Game
	second := createGame(t, s, command(draftBody)).Game
	ids := []string{first.ID, second.ID}
	publish(t, s, confirm(preview(t, s, ids...), ids...))
	for _, id := range ids {
		seedLineup(t, s, id)
		// Room for both holds in addition to the two main players.
		execGameSQL(t, s, "UPDATE game SET capacity=4 WHERE id=$1", id)
		execGameSQL(t, s, `UPDATE registration SET seat_offer_id=gen_random_uuid(),seat_offered_at=now()
			WHERE game_id=$1 AND status='WAITLIST'`, id)
		execGameSQL(t, s, `INSERT INTO delivery_job(team_id,game_id,kind,dedupe_key,payload,run_at)
			SELECT team_id,game_id,'SEAT_OFFER','seat-offer:'||seat_offer_id,
				jsonb_build_object('registrationId',id,'offerId',seat_offer_id),$2
			FROM registration WHERE game_id=$1 AND seat_offer_id IS NOT NULL`, id, now)
	}
	clock := now
	s.Access.Now = func() time.Time { return clock }
	messages := map[string]int64{}
	edited := map[int64]string{}
	sender := delivery.NotificationSender{Now: s.Access.Now, Offer: func(_ context.Context, chat int64, m delivery.OfferMessage) (int64, error) {
		if chat != -1000000000001 {
			t.Fatal("wrong chat")
		}
		if m.MessageID == 0 {
			id := int64(100 + len(messages))
			messages[m.OfferID] = id
			return id, nil
		}
		if messages[m.OfferID] != m.MessageID || edited[m.MessageID] != "" {
			t.Fatal("edit does not match the delivered offer", m)
		}
		edited[m.MessageID] = m.Text
		return m.MessageID, nil
	}}
	step := func(kind string, want bool) {
		t.Helper()
		w := sender.Worker(s.Pool)
		w.Kind = kind
		if worked, err := w.RunOnce(ctx); worked != want || err != nil {
			t.Fatalf("%s: worked=%v, err=%v", kind, worked, err)
		}
	}
	// Deliver one invitation per game and leave the other pending.
	execGameSQL(t, s, `UPDATE delivery_job j SET run_at=$1 FROM registration r
		WHERE j.kind='SEAT_OFFER' AND j.payload->>'registrationId'=r.id::text AND r.queue_seq=5`, now.Add(time.Hour))
	step("SEAT_OFFER", true)
	step("SEAT_OFFER", true)
	if _, err := s.CancelGame(ctx, testutil.North, first.ID, s.dima, command(`{"expectedVersion":2,"reason":null}`)); err != nil {
		t.Fatal(err)
	}
	clock = second.Conditions.StartsAt.Add(4 * time.Hour)
	for range 2 {
		if err := s.ProcessLifecycle(ctx); err != nil {
			t.Fatal(err)
		}
	}
	// Database time for the close jobs can be later than the fixture clock.
	clock = time.Now().Add(24 * time.Hour)
	step("SEAT_OFFER", false)
	step("CLOSE_SEAT_OFFER", true)
	step("CLOSE_SEAT_OFFER", true)
	step("CLOSE_SEAT_OFFER", false)
	both := edited[100] + edited[101]
	if len(messages) != 2 || !strings.Contains(both, "Игра отменена") || !strings.Contains(both, "Игра завершена") {
		t.Fatal(messages, edited)
	}
	checkLifecycle(t, s, `SELECT count(seat_offer_id)=0 AND count(*) FILTER(WHERE status='WAITLIST')=4 FROM registration`)
	checkLifecycle(t, s, `SELECT count(*)=2 FROM delivery_job WHERE kind='SEAT_OFFER' AND status='SUPERSEDED'`)
}
