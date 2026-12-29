package telegram

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/LedLimon/quizzy/backend/internal/testutil"
)

func TestCallbackLeaveCutoff(t *testing.T) {
	ctx := t.Context()
	pool, game := testutil.RegistrationGame(t)
	var batch, answer, redirect string
	client := Client{BotID: 8, Membership: Membership{Token: "test", Transport: transport(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/bottest/getUpdates":
			return reply("[" + batch + "]")
		case "/bottest/getChatMember":
			return reply(fmt.Sprintf(`{"user":{"id":%s,"first_name":"Игрок"},"status":"member"}`, r.PostFormValue("user_id")))
		case "/bottest/answerCallbackQuery":
			answer = r.PostFormValue("text")
			redirect = r.PostFormValue("url")
			return reply("true")
		default:
			t.Fatalf("unexpected Telegram request: %s", r.URL.Path)
			return nil, nil
		}
	})}}
	s := Updates{Pool: pool, Client: client, MiniAppURL: "https://t.me/quiz_bot/demo"}
	startIn := func(minutes int) {
		t.Helper()
		if _, err := pool.Exec(ctx, "UPDATE game SET starts_at=clock_timestamp()+make_interval(mins=>$2) WHERE id=$1", game, minutes); err != nil {
			t.Fatal(err)
		}
	}
	press := func(id, user int64, action string) {
		t.Helper()
		batch = fmt.Sprintf(`{"update_id":%d,"callback_query":{"id":"q%d","from":{"id":%d},"data":"%s:%s",
			"message":{"message_id":42,"date":123,"from":{"id":8,"is_bot":true},
			"chat":{"id":-1000000000001,"type":"supergroup"}}}}`, id, id, user, action, strings.ReplaceAll(game, "-", ""))
		if _, err := s.pollOnce(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	process := func(want string) {
		t.Helper()
		answer = ""
		if ok, err := s.ProcessOne(ctx); err != nil || !ok || !strings.Contains(answer, want) {
			t.Fatalf("wanted %q, got %q (processed=%v, err=%v)", want, answer, ok, err)
		}
	}
	const denied = "До игры час или меньше. Чтобы выписаться, напиши капитану"
	startIn(61)
	press(1, 99, "j")
	process("Ты в составе")
	press(2, 99, "l")
	process("Ты выписался")
	press(3, 99, "j")
	process("Ты в составе")
	press(4, 98, "j")
	process("резерве №1")
	press(5, 99, "l")
	startIn(59) // Already received, but the game has moved before processing.
	process(denied)
	startIn(60)
	press(6, 99, "l")
	process(denied)
	if answer != denied || redirect != "" {
		t.Fatalf("want captain guidance without redirect, got %q with URL %q", answer, redirect)
	}
	press(7, 98, "l")
	process("Ты выписался")
	press(8, 99, "j")
	process("уже в составе")
}
