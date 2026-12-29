package telegram

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/LedLimon/quizzy/backend/internal/delivery"
	"github.com/LedLimon/quizzy/backend/internal/storage"
	"github.com/LedLimon/quizzy/backend/internal/teams"
	"github.com/LedLimon/quizzy/backend/internal/testutil"
)

func TestSetupWithoutPin(t *testing.T) {
	ctx := t.Context()
	pool, err := storage.Open(ctx, testutil.Postgres(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := storage.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}

	const app = "https://t.me/quiz_bot/demo"
	roles := map[string]string{"1": "creator", "2": "administrator", "3": "member"}
	var replies []string
	client := Client{BotID: 42, Membership: Membership{Token: "test", Transport: transport(func(r *http.Request) (*http.Response, error) {
		chatID := r.PostFormValue("chat_id")
		switch r.URL.Path {
		case "/bottest/getChat":
			return reply(fmt.Sprintf(`{"id":%s,"type":"group","title":"Quiz"}`, chatID))
		case "/bottest/getChatMember":
			id := r.PostFormValue("user_id")
			if id == "42" {
				return reply(`{"user":{"id":42,"is_bot":true},"status":"administrator","can_pin_messages":false}`)
			}
			return reply(fmt.Sprintf(`{"user":{"id":%s,"first_name":"Test"},"status":%q}`, id, roles[id]))
		case "/bottest/sendMessage":
			replies = append(replies, chatID+" "+r.PostFormValue("text"))
			return reply(`{"message_id":83}`)
		case "/bottest/editMessageText":
			if chatID != "-1" || r.PostFormValue("message_id") != "83" || r.PostFormValue("reply_markup") != `{"inline_keyboard":[]}` {
				t.Fatal("manual setup did not replace the welcome button")
			}
			replies = append(replies, chatID+" "+r.PostFormValue("text"))
			return reply(`{"message_id":83}`)
		case "/bottest/pinChatMessage", "/bottest/unpinChatMessage":
			t.Fatalf("setup changed a pin: %s", r.URL.Path)
		default:
			t.Fatalf("unexpected Telegram request: %s", r.URL.Path)
		}
		return nil, nil
	})}}
	w := Updates{Pool: pool, Client: client, MiniAppURL: app, Teams: teams.Connector{Pool: pool, Telegram: client, Now: time.Now}}
	process := func(u update) {
		t.Helper()
		if err := w.save(ctx, u); err != nil {
			t.Fatal(err)
		}
		if worked, err := w.ProcessOne(ctx); err != nil || !worked {
			t.Fatalf("update %d: worked=%v err=%v", *u.ID, worked, err)
		}
	}
	check := func(sql string, args ...any) {
		t.Helper()
		var ok bool
		if err := pool.QueryRow(ctx, sql, args...).Scan(&ok); err != nil || !ok {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	setup := func(id, chatID, actor int64) string {
		t.Helper()
		before := len(replies)
		process(update{ID: &id, Message: &message{Text: "/setup", Chat: chat{ID: chatID, Type: "group"}, From: user{ID: actor}}})
		if len(replies) != before+1 || !strings.HasPrefix(replies[before], decimal(chatID)+" ") {
			t.Fatalf("expected one setup reply in %d, got %v", chatID, replies[before:])
		}
		return replies[before]
	}

	var added update
	if err := json.Unmarshal([]byte(`{"update_id":1,"my_chat_member":{
		"chat":{"id":-1,"type":"group"},"from":{"id":1},"date":1,
		"new_chat_member":{"user":{"id":42,"is_bot":true},"status":"administrator","can_pin_messages":false}}}`), &added); err != nil {
		t.Fatal(err)
	}
	process(added)
	check("SELECT NOT EXISTS (SELECT FROM team) AND NOT EXISTS (SELECT FROM team_member)")
	if len(replies) != 1 || !strings.HasPrefix(replies[0], "-1 👋 Привет! Я Quizzy.") {
		t.Fatalf("expected a welcome before setup, got %q", replies)
	}
	if text := setup(2, -3, 3); strings.Contains(text, "startapp") || !strings.Contains(text, "администратора") {
		t.Fatalf("unexpected reply to a regular member: %q", text)
	}
	check("SELECT NOT EXISTS (SELECT FROM team)")

	for _, tc := range []struct{ id, chatID, first, second int64 }{
		{3, -1, 2, 1}, // An administrator connects the group before its owner.
		{5, -2, 1, 2},
	} {
		initial := setup(tc.id, tc.chatID, tc.first)
		var key string
		if err := pool.QueryRow(ctx, "SELECT public_key FROM team WHERE chat_id=$1", tc.chatID).Scan(&key); err != nil {
			t.Fatalf("chat %d not connected: %v, reply %q", tc.chatID, err, initial)
		}
		if tc.chatID == -2 {
			// A repeated setup can also discover restored bot permissions.
			if _, err := pool.Exec(ctx, "UPDATE team SET bot_can_send=false, bot_can_deliver=false WHERE chat_id=-2"); err != nil {
				t.Fatal(err)
			}
		}
		link := app + "?startapp=" + key
		for _, text := range []string{initial, setup(tc.id+1, tc.chatID, tc.second)} {
			if !strings.Contains(text, link) || strings.Contains(text, "закреп") || strings.Contains(text, "игр нет") {
				t.Fatalf("expected %s in setup reply, got %q", link, text)
			}
		}
		check(`SELECT count(*)=1 AND bool_and(u.telegram_user_id=$2) FROM team_member m
			JOIN team t ON t.id=m.team_id JOIN app_user u ON u.id=m.user_id
			WHERE t.chat_id=$1 AND m.role='ADMIN' AND m.active`, tc.chatID, tc.first)
	}
	// Startup reconciliation must not recreate empty schedules.
	if err := (delivery.Worker{Pool: pool}).Refresh(ctx, ""); err != nil {
		t.Fatal(err)
	}
	check("SELECT count(DISTINCT public_key)=2 AND bool_and(bot_can_deliver AND bot_can_send) FROM team")
	check("SELECT NOT EXISTS (SELECT FROM delivery_job) AND NOT EXISTS (SELECT FROM audit_log) AND NOT EXISTS (SELECT FROM captain_task)")
}
