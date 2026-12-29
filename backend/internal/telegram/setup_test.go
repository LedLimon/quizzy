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
	client := Client{BotID: 42, Username: "quiz_bot", Membership: Membership{Token: "test", Transport: transport(func(r *http.Request) (*http.Response, error) {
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
			replies = append(replies, chatID+" "+r.PostFormValue("text")+" "+r.PostFormValue("reply_markup"))
			return reply(`{"message_id":83}`)
		case "/bottest/editMessageText":
			if (chatID != "1" && chatID != "2") || r.PostFormValue("message_id") != "83" || !strings.Contains(r.PostFormValue("reply_markup"), "Открыть Quizzy") {
				t.Fatal("manual setup did not replace the welcome button")
			}
			replies = append(replies, chatID+" "+r.PostFormValue("reply_markup"))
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
	setup := func(id, chatID, actor int64) {
		t.Helper()
		process(update{ID: &id, Message: &message{Text: "/setup", Chat: chat{ID: chatID, Type: "group"}, From: user{ID: actor}}})
	}
	join := func(id, group, actor int64) {
		t.Helper()
		var added update
		if err := json.Unmarshal([]byte(fmt.Sprintf(`{"update_id":%d,"my_chat_member":{
			"chat":{"id":%d,"type":"group","title":"Quiz"},"from":{"id":%d},"date":%d,
			"old_chat_member":{"user":{"id":42,"is_bot":true},"status":"left"},
			"new_chat_member":{"user":{"id":42,"is_bot":true},"status":"administrator"}}}`, id, group, actor, id)), &added); err != nil {
			t.Fatal(err)
		}
		process(added)
	}
	join(1, -3, 3)
	setup(2, -3, 3)
	if len(replies) != 0 {
		t.Fatalf("sent setup without /start: %q", replies)
	}
	for userID := int64(1); userID <= 2; userID++ {
		id := userID + 2
		process(update{ID: &id, Message: &message{Text: "/start", Chat: chat{ID: userID, Type: "private"}, From: user{ID: userID}}})
		if len(replies) != int(userID) || !strings.HasPrefix(replies[userID-1], decimal(userID)+" ") ||
			!strings.Contains(replies[userID-1], "https://t.me/quiz_bot?startgroup") || !strings.Contains(replies[userID-1], "manage_chat") {
			t.Fatalf("private group picker: %q", replies)
		}
	}
	join(5, -1, 1)
	if len(replies) != 3 || !strings.HasPrefix(replies[2], "1 ") || !strings.Contains(replies[2], "«Quiz»") || !strings.Contains(replies[2], "Подключить команду") {
		t.Fatalf("private welcome: %q", replies)
	}
	setup(6, -1, 2)
	setup(7, -4, 2)
	check("SELECT NOT EXISTS (SELECT FROM team) AND NOT EXISTS (SELECT FROM team_member)")
	if len(replies) != 3 {
		t.Fatal("stranger received a setup reply")
	}
	setup(8, -1, 1)
	setup(9, -1, 2)
	join(10, -1, 2)
	if len(replies) != 4 || !strings.HasPrefix(replies[3], "1 ") || !strings.Contains(replies[3], app+"?startapp=") {
		t.Fatalf("setup leaked: %q", replies)
	}
	check(`SELECT count(*)=1 AND bool_and(u.telegram_user_id=1 AND m.role='ADMIN') FROM team_member m JOIN app_user u ON u.id=m.user_id`)
	join(11, -2, 2)
	setup(12, -2, 2)
	if len(replies) != 6 || !strings.HasPrefix(replies[5], "2 ") || !strings.Contains(replies[5], app+"?startapp=") {
		t.Fatalf("second team: %q", replies)
	}
	// A promotion may reach another worker before the join, including
	// when granting administrator rights upgrades the group.
	advance := int64(14)
	bot := user{ID: 42, IsBot: true}
	process(update{ID: &advance, Bot: &memberChange{
		Chat: chat{ID: -5, Type: "group", Title: "Quiz"}, From: user{ID: 2}, Date: 14,
		Old: member{User: bot, Status: "member"}, New: member{User: bot, Status: "administrator"},
	}})
	join(13, -5, 1)
	if len(replies) != 7 || !strings.HasPrefix(replies[6], "1 ") {
		t.Fatalf("promotion overtook inviter: %q", replies)
	}
	upgrade := int64(15)
	process(update{ID: &upgrade, Message: &message{Chat: chat{ID: -5, Type: "group"}, MigrateTo: -1005}})
	setup(16, -1005, 2)
	if len(replies) != 7 {
		t.Fatal("promoter took over setup after migration")
	}
	setup(17, -1005, 1)
	if len(replies) != 8 || !strings.HasPrefix(replies[7], "1 ") {
		t.Fatalf("lost inviter after migration: %q", replies)
	}
	// Startup reconciliation must not recreate empty schedules.
	if err := (delivery.Worker{Pool: pool}).Refresh(ctx, ""); err != nil {
		t.Fatal(err)
	}
	check("SELECT count(DISTINCT public_key)=3 AND bool_and(bot_can_deliver AND bot_can_send) FROM team")
	check("SELECT NOT EXISTS (SELECT FROM delivery_job) AND NOT EXISTS (SELECT FROM audit_log) AND NOT EXISTS (SELECT FROM captain_task)")
}
