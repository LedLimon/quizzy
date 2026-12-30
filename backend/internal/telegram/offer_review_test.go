package telegram_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/LedLimon/quizzy/backend/internal/delivery"
	"github.com/LedLimon/quizzy/backend/internal/roster"
	"github.com/LedLimon/quizzy/backend/internal/storage"
	"github.com/LedLimon/quizzy/backend/internal/teams"
	"github.com/LedLimon/quizzy/backend/internal/telegram"
	"github.com/LedLimon/quizzy/backend/internal/testutil"
)

const reviewChat = -1000000000001
const reviewPlayer = 5000000007

type offerCheck struct {
	t                                *testing.T
	pool                             *pgxpool.Pool
	game, job, offer, markup, answer string
	client                           telegram.Client
	sends, edits                     int
	lose                             bool
}

func lostOffer(t *testing.T, guest bool) *offerCheck {
	t.Helper()
	pool, game := testutil.RegistrationGame(t)
	f := &offerCheck{t: t, pool: pool, game: game, lose: true}
	f.exec(`
		UPDATE game SET starts_at=clock_timestamp()+interval '1 hour',next_seq=3,
			captain_id=(SELECT id FROM team_member WHERE display_name='Дима' AND role='CAPTAIN');
		INSERT INTO registration(team_id,game_id,member_id,added_by,status,queue_seq,seat_offer_id,seat_offered_at)
		SELECT g.team_id,g.id,m.id,m.id,'WAITLIST',1,gen_random_uuid(),now()
		FROM game g JOIN team_member m ON m.team_id=g.team_id WHERE m.display_name='Юля'`)
	if guest {
		f.exec(`UPDATE registration SET member_id=NULL,guest_name='Саша'`)
	}
	f.exec(`SELECT reconcile_seat_offers(team_id,id) FROM game`)
	f.client = telegram.Client{BotID: 42, Username: "quiz_bot", Membership: telegram.Membership{
		Token: testutil.BotToken, Transport: botAPI(f.transport),
	}}
	f.step(true)
	if err := pool.QueryRow(t.Context(), `SELECT id,payload->>'offerId' FROM delivery_job WHERE kind='SEAT_OFFER'
		AND status='UNKNOWN' AND attempts=1`).Scan(&f.job, &f.offer); err != nil {
		t.Fatal(err)
	}
	f.step(false)
	return f
}

func (f *offerCheck) transport(r *http.Request) string {
	switch strings.TrimPrefix(r.URL.Path, "/bot"+testutil.BotToken+"/") {
	case "getChatMember":
		return success(fmt.Sprintf(`{"user":{"id":%s},"status":"member"}`, r.PostFormValue("user_id")))
	case "answerCallbackQuery":
		f.answer = r.PostFormValue("text")
		return success("true")
	case "sendMessage":
		f.sends++
		f.markup = r.PostFormValue("reply_markup")
		if f.lose {
			return "" // Telegram received the invitation but the response was lost.
		}
		return message(r.PostFormValue("chat_id"), "213")
	case "editMessageText":
		f.edits++
		if r.PostFormValue("chat_id") != fmt.Sprint(reviewChat) || r.PostFormValue("message_id") != "212" ||
			r.PostFormValue("reply_markup") != `{"inline_keyboard":[]}` || !strings.Contains(r.PostFormValue("text"), "Место подтверждено") {
			f.t.Errorf("wrong edit: %v", r.PostForm)
		}
		return message(fmt.Sprint(reviewChat), "212")
	}
	f.t.Errorf("unexpected Telegram request: %s", r.URL.Path)
	return ""
}

func (f *offerCheck) step(want bool) {
	f.t.Helper()
	sender := delivery.NotificationSender{Offer: f.client.DeliverOffer}
	if worked, err := sender.Worker(f.pool).RunOnce(f.t.Context()); err != nil || worked != want {
		f.t.Fatalf("worker: %v, %v, want %v", worked, err, want)
	}
}

func (f *offerCheck) exec(sql string, args ...any) {
	f.t.Helper()
	if _, err := f.pool.Exec(f.t.Context(), sql, args...); err != nil {
		f.t.Fatal(err)
	}
}

func (f *offerCheck) check(sql string, args ...any) {
	f.t.Helper()
	var ok bool
	if err := f.pool.QueryRow(f.t.Context(), sql, args...).Scan(&ok); err != nil || !ok {
		f.t.Fatalf("%s: %v", sql, err)
	}
}

func (f *offerCheck) send(id int, body string) {
	f.t.Helper()
	req := httptest.NewRequest("POST", "https://example.org/telegram/webhook",
		strings.NewReader(fmt.Sprintf(`{"update_id":%d,%s}`, id, body)))
	req.Header.Set("X-Telegram-Bot-Api-Secret-Token", "secret")
	w := httptest.NewRecorder()
	updates := telegram.Updates{Pool: f.pool, Client: f.client}
	updates.Webhook("secret")(w, req)
	if w.Code != 200 {
		f.t.Fatal(w.Code)
	}
	f.answer = ""
	if _, err := updates.ProcessOne(f.t.Context()); err != nil {
		f.t.Fatal(err)
	}
}

func (f *offerCheck) decision(decision string) string {
	var reply string
	if decision == "FOUND" {
		reply = fmt.Sprintf(`,"reply_to_message":{"message_id":212,"date":123,"from":{"id":42,"is_bot":true},
		"chat":{"id":%d,"type":"supergroup"},"reply_markup":%s}`, reviewChat, f.markup)
	}
	return fmt.Sprintf(`"message":{"from":{"id":%d},"chat":{"id":%d,"type":"supergroup"},
		"text":"/review_offer@quiz_bot %s %s 1"%s}`, testutil.DimaTelegram, reviewChat, decision, f.job, reply)
}

func (f *offerCheck) press(id int, user int64, message int, offer string) {
	f.t.Helper()
	f.send(id, fmt.Sprintf(`"callback_query":{"id":"q%d","from":{"id":%d},"data":"a:%s",
			"message":{"message_id":%d,"date":123,"from":{"id":42,"is_bot":true},
			"chat":{"id":%d,"type":"supergroup"}}}`, id, user, strings.ReplaceAll(offer, "-", ""), message, reviewChat))
}

func TestSeatOfferLostReplyFound(t *testing.T) {
	f := lostOffer(t, false)
	// A fresh worker can't resend UNKNOWN or trust a press as a review.
	f.pool.Close()
	var err error
	f.pool, err = storage.Open(t.Context(), f.pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.pool.Close)
	f.step(false)
	f.press(1, reviewPlayer, 212, f.offer)
	if !strings.Contains(f.answer, "больше не действует") {
		t.Fatal(f.answer)
	}

	found := f.decision("FOUND")
	for i, bad := range []string{
		strings.Replace(found, fmt.Sprint(testutil.DimaTelegram), fmt.Sprint(reviewPlayer), 1),
		strings.ReplaceAll(found, fmt.Sprint(reviewChat), "-1000000000002"),
		strings.Replace(found, fmt.Sprint(reviewChat), "-1000000000002", 1),
		strings.Replace(found, f.job+" 1", f.job+" 2", 1),
		strings.Replace(found, `"id":42`, `"id":41`, 1),
		strings.Replace(found, `"message_id":212`, `"message_id":42`, 1), // team's publication
		strings.ReplaceAll(found, strings.ReplaceAll(f.offer, "-", ""), strings.Repeat("a", 32)),
		strings.Replace(found, `"d:`, `"a:`, 1),
		strings.Replace(found, `"reply_markup"`, `"unused"`, 1),
		strings.Replace(found, `"message_id":212`, `"message_id":212,"forward_origin":{}`, 1),
		strings.Replace(f.decision("ABSENT"), "ABSENT", "FOUND", 1),
	} {
		f.send(10+i, bad)
		f.check(`SELECT status='UNKNOWN' AND a.checked_at IS NULL FROM delivery_job j
			JOIN delivery_attempt a ON a.job_id=j.id WHERE j.id=$1`, f.job)
	}
	f.send(30, found)
	f.send(31, f.decision("ABSENT"))
	f.check(`SELECT p.message_id=212 AND p.chat_id=$2 AND a.checked_at IS NOT NULL AND a.offer_review='FOUND'
		AND (SELECT count(*) FROM audit_log WHERE entity_id=j.id AND actor_id=$3)=1
		FROM delivery_job j JOIN delivery_attempt a ON a.job_id=j.id JOIN seat_offer_message p USING(dedupe_key)
		WHERE j.id=$1`, f.job, reviewChat, testutil.Dima)
	f.press(32, testutil.DimaTelegram, 212, f.offer)
	f.press(33, reviewPlayer, 213, f.offer)
	f.check(`SELECT status='WAITLIST' FROM registration`)
	for range 2 {
		f.press(34, reviewPlayer, 212, f.offer)
		if !strings.Contains(f.answer, "Место подтверждено") {
			t.Fatal(f.answer)
		}
	}
	f.press(35, reviewPlayer, 212, f.offer)
	f.check(`SELECT status='MAIN' AND promotion_number=1 AND seat_offer_id IS NULL
		AND (SELECT count(*) FROM audit_log WHERE action='OFFER_ACCEPTED')=1 FROM registration`)
	f.step(true)
	f.step(false)
	if f.edits != 1 || f.sends != 1 {
		t.Fatal(f.edits, f.sends)
	}
}

func (f *offerCheck) pass() error {
	service := roster.Service{DB: f.pool, Access: teams.Access{Pool: f.pool, Members: members{}, Now: time.Now}}
	cmd := roster.OfferCommand{Command: roster.Command{Caller: roster.Callback(testutil.Dima),
		TeamID: testutil.North, GameID: f.game, Key: uuid.NewString()}, OfferID: f.offer}
	_, err := service.PassOffer(f.t.Context(), cmd)
	return err
}

func TestSeatOfferReviewPass(t *testing.T) {
	f := lostOffer(t, false)
	f.exec(`INSERT INTO registration(team_id,game_id,member_id,added_by,status,queue_seq)
		SELECT g.team_id,g.id,m.id,m.id,'WAITLIST',2
		FROM game g JOIN team_member m ON m.team_id=g.team_id WHERE m.display_name='Петя'`)
	f.send(1, f.decision("FOUND"))
	f.check(`SELECT message_id=212 FROM seat_offer_message`)
	// PASS commits while the callback is waiting for Telegram membership.
	// The callback already resolved the game and hold before the transfer.
	f.client.Transport = botAPI(func(r *http.Request) string {
		if strings.HasSuffix(r.URL.Path, "/getChatMember") {
			if err := f.pass(); err != nil {
				t.Fatal(err)
			}
		}
		return f.transport(r)
	})
	f.press(2, reviewPlayer, 212, f.offer)
	if !strings.Contains(f.answer, "больше не действует") {
		t.Fatal(f.answer)
	}
	f.check(`SELECT status='LEFT' AND promotion_number=0 AND seat_offer_id IS NULL
		AND NOT EXISTS (SELECT FROM audit_log WHERE action='OFFER_ACCEPTED')
		AND (SELECT count(*) FROM delivery_job WHERE kind='CLOSE_SEAT_OFFER')=1 FROM registration WHERE queue_seq=1`)
	f.check(`SELECT count(*)=1 FROM registration r JOIN delivery_job j ON j.dedupe_key='seat-offer:'||r.seat_offer_id
		WHERE r.queue_seq=2 AND r.status='WAITLIST' AND j.status='PENDING' AND r.seat_offer_id<>$1`, f.offer)
}

func TestSeatOfferReviewReplacement(t *testing.T) {
	for _, decision := range []string{"ABSENT", "REISSUE"} {
		t.Run(decision, func(t *testing.T) {
			f := lostOffer(t, false)
			if decision == "REISSUE" {
				// A legacy, manually entered number is not evidence. Preserve it.
				f.exec(`UPDATE delivery_job SET status='SENT',message_id=212 WHERE id=$1`, f.job)
				f.exec(`UPDATE delivery_attempt SET checked_at='2026-01-01',checked_chat_id=chat_id,
					checked_message_id=212 WHERE job_id=$1`, f.job)
				f.send(1, f.decision("FOUND"))
				f.check(`SELECT NOT EXISTS(SELECT FROM seat_offer_message)`)
			}
			f.exec(`CREATE TABLE held AS SELECT id,queue_seq,seat_offered_at,seat_offer_id AS token FROM registration`)
			old := f.decision("FOUND")
			f.send(2, f.decision(decision))
			f.send(3, f.decision(decision))
			f.check(`SELECT j.status='SUPERSEDED' AND a.checked_at IS NOT NULL AND a.offer_review=$2
				AND (SELECT count(*) FROM delivery_job WHERE kind='SEAT_OFFER' AND status='PENDING')=1
				AND (SELECT count(*) FROM audit_log WHERE entity_id=j.id)=1
				FROM delivery_job j JOIN delivery_attempt a ON a.job_id=j.id WHERE j.id=$1`, f.job, decision)
			if decision == "REISSUE" {
				f.check(`SELECT checked_message_id=212 AND checked_at='2026-01-01' FROM delivery_attempt WHERE job_id=$1`, f.job)
			}
			f.lose = false
			f.step(true)
			f.step(false)
			f.send(4, old)
			f.press(5, reviewPlayer, 212, f.offer)
			f.press(6, reviewPlayer, 213, f.offer)
			f.check(`SELECT r.status='WAITLIST' AND r.original_offer_id=h.token AND r.seat_offer_id<>h.token
				AND p.message_id=213 FROM registration r JOIN held h USING(id,queue_seq,seat_offered_at)
				JOIN seat_offer_message p ON p.dedupe_key='seat-offer:'||r.seat_offer_id`)
			if f.sends != 2 || f.edits != 0 {
				t.Fatal(f.sends, f.edits)
			}
			var renewed string
			if err := f.pool.QueryRow(t.Context(), "SELECT seat_offer_id FROM registration").Scan(&renewed); err != nil {
				t.Fatal(err)
			}
			f.press(7, reviewPlayer, 213, renewed)
			f.check(`SELECT status='MAIN' AND promotion_number=1 FROM registration`)
		})
	}
}

func TestSeatOfferReviewStale(t *testing.T) {
	f := lostOffer(t, false)
	// A manager of another team, an expired game, or the wrong original
	// chat must not authorize even an absence decision.
	f.send(1, strings.Replace(f.decision("ABSENT"), fmt.Sprint(testutil.DimaTelegram), "5000000004", 1))
	f.exec(`UPDATE game SET starts_at=now()-interval '1 minute'`)
	f.send(2, f.decision("FOUND"))
	f.send(3, f.decision("ABSENT"))
	f.exec(`UPDATE game SET starts_at=now()+interval '1 hour'`)
	f.exec(`UPDATE delivery_attempt SET chat_id=-200 WHERE job_id=$1`, f.job)
	f.send(4, f.decision("REISSUE"))
	f.exec(`UPDATE delivery_attempt SET chat_id=$2 WHERE job_id=$1`, f.job, reviewChat)
	f.exec(`UPDATE delivery_job SET payload=payload||jsonb_build_object('memberId',gen_random_uuid()) WHERE id=$1`, f.job)
	f.send(5, f.decision("FOUND"))
	f.exec(`UPDATE delivery_job SET payload=payload||jsonb_build_object('memberId',m.member_id)
		FROM registration_responsible m WHERE id=$1`, f.job)
	f.check(`SELECT status='UNKNOWN' FROM delivery_job WHERE id=$1`, f.job)
	f.send(6, fmt.Sprintf(`"message":{"chat":{"id":%d,"type":"group"},"migrate_to_chat_id":-1000000009991}`, reviewChat))
	f.send(7, f.decision("FOUND"))
	f.send(8, strings.ReplaceAll(f.decision("FOUND"), fmt.Sprint(reviewChat), "-1000000009991"))
	f.send(9, strings.ReplaceAll(f.decision("ABSENT"), fmt.Sprint(reviewChat), "-1000000009991"))
	f.check(`SELECT j.status='UNKNOWN' AND a.checked_at IS NULL AND (SELECT count(*) FROM delivery_job
		WHERE kind='SEAT_OFFER' AND status='PENDING')=1 FROM delivery_job j JOIN delivery_attempt a ON a.job_id=j.id
		WHERE j.id=$1`, f.job)
}

func TestSeatOfferReviewCaptainChanged(t *testing.T) {
	f := lostOffer(t, true)
	// A different captain becomes responsible for this guest while the
	// bot is verifying the manager, who still has team-wide permissions.
	f.client.Transport = botAPI(func(r *http.Request) string {
		f.exec(`UPDATE game SET captain_id=(SELECT id FROM team_member WHERE display_name='Петя');
			SELECT reconcile_seat_offers(team_id,id) FROM game`)
		return f.transport(r)
	})
	f.send(1, f.decision("FOUND"))
	f.client.Transport = botAPI(f.transport)
	f.send(2, f.decision("ABSENT"))
	f.check(`SELECT j.status='UNKNOWN' AND a.checked_at IS NULL AND (SELECT count(*) FROM delivery_job
		WHERE kind='SEAT_OFFER' AND status='PENDING')=1 FROM delivery_job j JOIN delivery_attempt a ON a.job_id=j.id
		WHERE j.id=$1`, f.job)
}

func TestSeatOfferReviewClosed(t *testing.T) {
	f := lostOffer(t, false)
	if err := f.pass(); err != nil {
		t.Fatal(err)
	}
	for i, decision := range []string{"FOUND", "ABSENT", "REISSUE"} {
		f.send(i+1, f.decision(decision))
	}
	f.check(`SELECT j.status='UNKNOWN' AND a.checked_at IS NULL AND NOT EXISTS (
		SELECT FROM delivery_job WHERE kind='SEAT_OFFER' AND status='PENDING')
		FROM delivery_job j JOIN delivery_attempt a ON a.job_id=j.id WHERE j.id=$1`, f.job)
}
