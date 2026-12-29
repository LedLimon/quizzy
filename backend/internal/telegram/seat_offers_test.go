package telegram_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/LedLimon/quizzy/backend/internal/delivery"
	"github.com/LedLimon/quizzy/backend/internal/roster"
	"github.com/LedLimon/quizzy/backend/internal/teams"
	"github.com/LedLimon/quizzy/backend/internal/telegram"
	"github.com/LedLimon/quizzy/backend/internal/testutil"
)

func TestSeatOfferChat(t *testing.T) {
	ctx := t.Context()
	pool, game := testutil.RegistrationGame(t)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	check := func(sql string, args ...any) {
		t.Helper()
		var ok bool
		if err := pool.QueryRow(ctx, sql, args...).Scan(&ok); err != nil || !ok {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	const chat, other = "-1000000000001", "-1000000000002"
	const captain, julia, peter = testutil.DimaTelegram, 5000000007, 5000000008
	exec(`UPDATE game SET starts_at=clock_timestamp()+interval '45 minutes',next_seq=5,
		captain_id=(SELECT id FROM team_member WHERE team_id=$1 AND user_id=$2)`, testutil.North, testutil.Dima)
	exec(`INSERT INTO registration(team_id,game_id,member_id,guest_name,invited_by,added_by,status,queue_seq)
		SELECT g.team_id,g.id,m.id,q.name,i.id,g.captain_id,q.status,q.seq
		FROM game g CROSS JOIN (VALUES
			(1,'MAIN','Дима',NULL,NULL),(2,'WAITLIST',NULL,'Саша <&>','Юля'),
			(3,'WAITLIST',NULL,'Саша <&>',NULL),(4,'WAITLIST','Петя',NULL,NULL)
		) q(seq,status,player,name,inviter)
		LEFT JOIN team_member m ON m.team_id=g.team_id AND m.display_name=q.player
		LEFT JOIN team_member i ON i.team_id=g.team_id AND i.display_name=q.inviter`)
	var when string
	if err := pool.QueryRow(ctx, `SELECT to_char(starts_at AT TIME ZONE time_zone,'DD.MM.YYYY HH24:MI') FROM game`).Scan(&when); err != nil {
		t.Fatal(err)
	}
	svc := roster.Service{DB: pool, Access: teams.Access{Pool: pool, Members: members{}, Now: time.Now}}
	cmd := roster.Command{Caller: roster.Callback(testutil.Dima), TeamID: testutil.North, GameID: game, Key: uuid.NewString()}
	for range 2 {
		_, err := svc.ChangeLimits(ctx, roster.LimitsCommand{Command: cmd, Capacity: 3, ExpectedVersion: 1, WaitlistEnabled: true})
		if err != nil {
			t.Fatal(err)
		}
	}

	type invitation struct{ id, accept, decline string }
	posts := map[int64]invitation{}
	edits := map[string]string{}
	var answer string
	var loseEdit bool
	api := botAPI(func(r *http.Request) string {
		method := strings.TrimPrefix(r.URL.Path, "/bot"+testutil.BotToken+"/")
		switch method {
		case "getChatMember":
			return success(fmt.Sprintf(`{"user":{"id":%s,"first_name":"Игрок"},"status":"member"}`, r.PostFormValue("user_id")))
		case "answerCallbackQuery":
			answer = r.PostFormValue("text")
			return success("true")
		}
		text := r.PostFormValue("text")
		var keys telegram.PinKeyboard
		if r.PostFormValue("chat_id") != chat || r.PostFormValue("parse_mode") != "HTML" ||
			!strings.Contains(text, "Квиз") || !strings.Contains(text, when) ||
			json.Unmarshal([]byte(r.PostFormValue("reply_markup")), &keys) != nil {
			t.Fatalf("unexpected %s: %v", method, r.PostForm)
		}
		switch method {
		case "sendMessage":
			if len(keys.Rows) != 1 || len(keys.Rows[0]) != 2 || keys.Rows[0][0].Text != "Подтверждаю" ||
				keys.Rows[0][1].Text != "Не смогу" || strings.Count(text, "tg://") != 1 {
				t.Fatal(text, keys)
			}
			for user, name := range map[int64]string{julia: "Юля", captain: "Дима", peter: "Петя"} {
				if !strings.Contains(text, fmt.Sprintf(`href="tg://user?id=%d">%s</a>`, user, name)) {
					continue
				}
				if posts[user].id != "" || strings.Contains(text, "легионера «Саша &lt;&amp;&gt;»") != (user != peter) {
					t.Fatal("duplicate or misaddressed offer", text)
				}
				id := fmt.Sprint(71 + len(posts))
				posts[user] = invitation{id, keys.Rows[0][0].CallbackData, keys.Rows[0][1].CallbackData}
				return message(chat, id)
			}
		case "editMessageText":
			id := r.PostFormValue("message_id")
			if len(keys.Rows) != 0 || strings.Contains(text, "tg://") {
				t.Fatal("decision must remove buttons without a second mention")
			}
			if previous := edits[id]; previous != "" {
				if previous != text {
					t.Fatal("different decision on retry")
				}
				return rejected(400, "Bad Request: message is not modified")
			}
			edits[id] = text
			if loseEdit {
				loseEdit = false
				return ""
			}
			return message(chat, id)
		}
		t.Fatalf("unexpected %s: %v", method, r.PostForm)
		return ""
	})
	client := telegram.Client{BotID: 42, Membership: telegram.Membership{Token: testutil.BotToken, Transport: api}}
	drain := func() {
		t.Helper()
		sender := delivery.NotificationSender{MiniAppURL: "https://t.me/quiz_bot/demo", Send: client.SendNotification, Offer: client.DeliverOffer}
		for range 6 {
			worked, err := sender.Worker(pool).RunOnce(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if !worked {
				return
			}
		}
		t.Fatal("notification queue did not drain")
	}
	press := func(id int, user int64, group, msg, data, want string) {
		t.Helper()
		updates := telegram.Updates{Pool: pool, Client: client}
		body := fmt.Sprintf(`{"update_id":%d,"callback_query":{"id":"q%d","from":{"id":%d},"data":%q,
			"message":{"message_id":%s,"date":123,"from":{"id":42,"is_bot":true},
			"chat":{"id":%s,"type":"supergroup"}}}}`, id, id, user, data, msg, group)
		r := httptest.NewRequest("POST", "https://example.org/telegram/webhook", strings.NewReader(body))
		r.Header.Set("X-Telegram-Bot-Api-Secret-Token", "secret")
		w := httptest.NewRecorder()
		updates.Webhook("secret")(w, r)
		answer = ""
		if worked, err := updates.ProcessOne(ctx); err != nil || w.Code != 200 || !worked || !strings.Contains(answer, want) {
			t.Fatalf("press %d: want %q got %q, HTTP %d, worked=%v err=%v", id, want, answer, w.Code, worked, err)
		}
	}
	drain()
	a, b := posts[julia], posts[captain]
	if len(posts) != 2 || a.id == "" || b.id == "" || a.accept == b.accept {
		t.Fatal(posts)
	}
	const stale = "Кнопка больше не действует"
	press(1, captain, chat, a.id, a.accept, stale)
	press(2, julia, other, a.id, a.accept, stale)
	press(3, julia, chat, b.id, a.accept, stale)
	press(4, 99, chat, b.id, b.decline, stale)
	check(`SELECT count(seat_offer_id)=2 AND NOT EXISTS(SELECT FROM app_user WHERE telegram_user_id=99) FROM registration`)

	for range 2 {
		press(5, julia, chat, a.id, a.accept, "Место подтверждено")
	}
	press(6, julia, chat, a.id, a.decline, stale)
	check(`SELECT count(seat_offer_id)=1 AND bool_or(queue_seq=2 AND status='MAIN')
		AND bool_or(queue_seq=3 AND seat_offer_id IS NOT NULL)
		AND (SELECT count(*) FROM audit_log WHERE action='OFFER_ACCEPTED')=1
		AND (SELECT count(*) FROM delivery_job WHERE kind='REFRESH_PIN' AND payload->>'reason'='OFFER_ACCEPTED')=1
		FROM registration`)
	loseEdit = true
	drain()
	check(`SELECT status='PENDING' FROM delivery_job WHERE kind='PROMOTED'`)
	exec(`UPDATE delivery_job SET run_at=now() WHERE kind='PROMOTED'`)
	drain()
	check(`SELECT status='SENT' AND attempts=2 FROM delivery_job WHERE kind='PROMOTED'`)
	press(7, captain, chat, b.id, b.decline, "Приглашение отклонено")
	press(8, captain, chat, b.id, b.accept, stale)
	drain()
	c := posts[peter]
	if len(posts) != 3 || c.id == "" || !strings.Contains(edits[a.id], "Место подтверждено") ||
		!strings.Contains(edits[b.id], "Приглашение отклонено") {
		t.Fatal(posts, edits)
	}
	press(9, peter, chat, c.id, c.accept, "Место подтверждено")
	drain()
	if len(edits) != 3 || !strings.Contains(edits[c.id], "Петя") {
		t.Fatal(edits)
	}
	check(`SELECT count(seat_offer_id)=0 AND count(*) FILTER(WHERE status='MAIN')=3
		AND bool_or(queue_seq=3 AND status='LEFT') AND bool_or(queue_seq=4 AND status='MAIN')
		AND NOT EXISTS(SELECT FROM app_user WHERE can_dm) FROM registration`)
}
