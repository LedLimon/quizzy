package telegram_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LedLimon/quizzy/backend/internal/app"
	"github.com/LedLimon/quizzy/backend/internal/config"
	"github.com/LedLimon/quizzy/backend/internal/delivery"
	"github.com/LedLimon/quizzy/backend/internal/telegram"
	"github.com/LedLimon/quizzy/backend/internal/testutil"
)

func TestNotificationWebhook(t *testing.T) {
	ctx := t.Context()
	pool, game := testutil.RegistrationGame(t)
	if _, err := pool.Exec(ctx, `UPDATE game SET captain_id=(SELECT id FROM team_member WHERE team_id=$1 AND user_id=$2)`, testutil.North, testutil.Dima); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{ExternalDeliveryEnabled: true, TelegramBotUsername: "quiz_bot", TelegramBotToken: testutil.BotToken,
		TelegramUpdateMode: "webhook", TelegramWebhookSecret: "secret", DefaultTimeZone: time.UTC, PinFormat: "rich", MiniAppShortName: "demo"}
	old := http.DefaultTransport
	defer func() { http.DefaultTransport = old }()
	var mu sync.Mutex
	posts := map[string][]string{}
	http.DefaultTransport = botAPI(func(r *http.Request) string {
		chat := r.PostFormValue("chat_id")
		switch strings.TrimPrefix(r.URL.Path, "/bot"+testutil.BotToken+"/") {
		case "getMe":
			return success(`{"id":42,"is_bot":true,"username":"quiz_bot"}`)
		case "setWebhook", "answerCallbackQuery":
			return success("true")
		case "getChatMember":
			return success(fmt.Sprintf(`{"user":{"id":%s,"first_name":"Игрок"},"status":"member"}`, r.PostFormValue("user_id")))
		case "editMessageText":
			return message(chat, r.PostFormValue("message_id"))
		case "sendMessage":
			if chat == "5000000003" && strings.Contains(r.PostFormValue("reply_markup"), "startgroup") {
				return message(chat, "72")
			}
			if r.PostFormValue("parse_mode") != "HTML" || !strings.Contains(r.PostFormValue("text"), "https://t.me/quiz_bot/demo?startapp=north") {
				t.Error("wrong notification format or link")
			}
			mu.Lock()
			posts[chat] = append(posts[chat], r.PostFormValue("text"))
			mu.Unlock()
			return message(chat, "73")
		default:
			t.Error("unexpected Telegram request")
			return ""
		}
	})
	mux := app.New(pool, cfg, time.Now)
	stop, err := app.StartTelegram(ctx, mux, pool, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	wait := func(query string) {
		t.Helper()
		for until := time.Now().Add(15 * time.Second); time.Now().Before(until); time.Sleep(50 * time.Millisecond) {
			var ok bool
			if err := pool.QueryRow(ctx, query).Scan(&ok); err != nil {
				t.Fatal(err)
			}
			if ok {
				return
			}
		}
		t.Fatal("timeout waiting for " + query)
	}
	post := func(id int, body string) {
		t.Helper()
		r := httptest.NewRequest("POST", "https://example.org/telegram/webhook", strings.NewReader(fmt.Sprintf(`{"update_id":%d,%s}`, id, body)))
		r.Header.Set("X-Telegram-Bot-Api-Secret-Token", "secret")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatal(w.Code)
		}
		wait(fmt.Sprintf("SELECT EXISTS(SELECT FROM telegram_inbox WHERE update_id=%d AND status='DONE')", id))
	}
	post(1, `"message":{"chat":{"id":5000000003,"type":"private"},"from":{"id":5000000003},"text":"/start"}`)
	press := func(id, user int, action string) {
		post(id, fmt.Sprintf(`"callback_query":{"id":"q%d","from":{"id":%d},"data":"%s:%s",
  "message":{"message_id":42,"date":123,"from":{"id":42,"is_bot":true},"chat":{"id":-1000000000001,"type":"supergroup"}}}`,
			id, user, action, strings.ReplaceAll(game, "-", "")))
	}
	press(2, 7, "j")
	press(3, 8, "j")
	press(4, 7, "l")
	wait(`SELECT count(*)=2 FROM delivery_job WHERE kind IN ('BOOK_NOW','PROMOTED') AND status='SENT' AND message_id=73`)
	mu.Lock()
	defer mu.Unlock()
	dm, group := posts["5000000003"], posts["-1000000000001"]
	if len(posts) != 2 || len(dm) != 1 || !strings.Contains(dm[0], "пора бронировать") ||
		len(group) != 1 || !strings.Contains(group[0], `href="tg://user?id=8"`) || strings.Contains(group[0], "5000000003") {
		t.Fatalf("unexpected Telegram delivery: %v", posts)
	}
}

func TestNotificationResponse(t *testing.T) {
	for _, tc := range []struct {
		name, reply string
		want        error
	}{
		{"blocked", rejected(403, "Forbidden"), delivery.ErrAccessDenied},
		{"no chat", rejected(400, "Bad Request: chat not found"), delivery.ErrAccessDenied},
		{"bad formatting", rejected(400, "Bad Request: can't parse entities"), delivery.ErrPermanent},
		{"wrong recipient", message("2", "17"), nil},
		{"no message id", message("1", "0"), nil},
		{"lost reply", "", nil},
		{"server error", rejected(500, "unknown"), nil},
		{"rate limit", rejected(429, "limited"), &delivery.RateLimit{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := telegram.Client{BotID: 42, Membership: telegram.Membership{Token: testutil.BotToken, Transport: botAPI(func(*http.Request) string { return tc.reply })}}
			id, err := client.SendNotification(context.Background(), 1, "message")
			var limit *delivery.RateLimit
			if id != 0 || err == nil {
				t.Fatalf("id=%d err=%v", id, err)
			}
			switch {
			case tc.want == nil:
				if errors.Is(err, delivery.ErrPermanent) || errors.Is(err, delivery.ErrAccessDenied) || errors.Is(err, delivery.ErrNotSent) || errors.As(err, &limit) {
					t.Fatalf("ambiguous response classified as rejection: %v", err)
				}
			case errors.As(tc.want, &limit):
				if !errors.As(err, &limit) || limit.RetryAfter != time.Minute {
					t.Fatal(err)
				}
			case !errors.Is(err, tc.want):
				t.Fatal(err)
			}
		})
	}
}
