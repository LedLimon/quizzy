package delivery_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/LedLimon/quizzy/backend/internal/delivery"
)

func TestSeatOfferTransfer(t *testing.T) {
	f := newReminderClock(t)
	f.clock = time.Now().UTC().Truncate(time.Second)
	start := f.clock.Add(4 * time.Hour).Format(time.RFC3339)
	game := f.publish(start, `,"minToBook":1,"capacity":1`)
	// Account for the captain's booking check before any offers exist.
	expectText(t, f.tick(f.clock.Format(time.RFC3339), 1), "Проверь бронь")
	f.call("PUT", game+"/registrations/me", "", 200)
	f.call("POST", game+"/registrations", `{"guestName":"Саша"}`, 200)
	edit := func(version int, field string) {
		t.Helper()
		f.call("PATCH", game, fmt.Sprintf(`{"expectedVersion":%d,"confirmedStartsAt":%q,"fields":{%s}}`, version, start, field), 200)
	}
	edit(2, `"capacity":2`)
	f.exec(`CREATE TABLE held AS SELECT id,queue_seq,seat_offered_at,guest_name,seat_offer_id
		FROM registration WHERE seat_offer_id IS NOT NULL`)
	var julia, peter string
	if err := f.pool.QueryRow(t.Context(), `SELECT j.id,p.id FROM team_member j,team_member p
		WHERE j.display_name='Юля' AND p.display_name='Петя'`).Scan(&julia, &peter); err != nil {
		t.Fatal(err)
	}
	transfer := func(version int, member string) {
		t.Helper()
		edit(version, fmt.Sprintf(`"captainId":%q`, member))
	}
	var sent []delivery.OfferMessage
	var onSend func() error
	f.sender.Offer = func(_ context.Context, chat int64, m delivery.OfferMessage) (int64, error) {
		if chat != -1000000000001 {
			t.Fatal("wrong team", chat)
		}
		if m.MessageID != 0 {
			return m.MessageID, nil
		}
		sent = append(sent, m)
		if onSend != nil {
			fn := onSend
			onSend = nil
			if err := fn(); err != nil {
				return 0, err
			}
		}
		return int64(200 + len(sent)), nil
	}
	drain := func() { f.tick(f.clock.Add(time.Minute).Format(time.RFC3339), 0) }
	// No send has started. Only the replacement should reach Telegram.
	transfer(3, julia)
	drain()
	if len(sent) != 1 || !strings.Contains(sent[0].Text, "tg://user?id=5000000007") {
		t.Fatal(sent)
	}
	transfer(4, peter)
	drain()
	if len(sent) != 2 || !strings.Contains(sent[1].Text, "tg://user?id=5000000008") ||
		sent[0].OfferID == sent[1].OfferID {
		t.Fatal("expected a fresh offer for the new captain", sent)
	}
	f.check(`SELECT count(*)=1 FROM held h JOIN registration r USING(id,queue_seq,seat_offered_at,guest_name)
		JOIN seat_offer_message p ON p.dedupe_key='seat-offer:'||r.seat_offer_id AND p.registration_id=r.id::text
		JOIN registration_responsible m ON m.registration_id=r.id AND m.member_id::text=p.member_id
		WHERE r.status='WAITLIST' AND r.seat_offer_id=$1 AND h.seat_offer_id<>$2
			AND m.member_id=$3 AND p.message_id=202`, sent[1].OfferID, sent[0].OfferID, peter)
	f.check(`SELECT count(*)=3 AND count(*) FILTER(WHERE status='SUPERSEDED')=1
		FROM delivery_job WHERE kind='SEAT_OFFER'`)

	// The send has committed SENDING. Even if its reply arrives after
	// another PATCH, it can only complete (and close) the old version.
	transfer(5, julia)
	onSend = func() error {
		f.check(`SELECT status='SENDING' FROM delivery_job WHERE dedupe_key=$1`, "seat-offer:"+sent[2].OfferID)
		transfer(6, peter)
		return nil
	}
	drain()
	if len(sent) != 4 || !strings.Contains(sent[3].Text, "tg://user?id=5000000008") {
		t.Fatal(sent)
	}
	f.check(`SELECT status='SENT' AND message_id=203 FROM delivery_job WHERE dedupe_key=$1`,
		"close-seat-offer:"+sent[2].OfferID)

	// Restart after losing Telegram's reply. Only an actual change of
	// recipient permits a new send, with the old attempt still UNKNOWN.
	transfer(7, julia)
	onSend = func() error { return context.DeadlineExceeded }
	drain()
	drain()
	if len(sent) != 5 {
		t.Fatal(sent)
	}
	transfer(8, peter)
	drain()
	if len(sent) != 6 || !strings.Contains(sent[5].Text, "tg://user?id=5000000008") {
		t.Fatal(sent)
	}
	f.check(`SELECT status='UNKNOWN' AND attempts=1 FROM delivery_job WHERE dedupe_key=$1`,
		"seat-offer:"+sent[4].OfferID)
}
