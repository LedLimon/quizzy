package telegram

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/LedLimon/quizzy/backend/internal/storage"
	"github.com/LedLimon/quizzy/backend/internal/teams"
	"github.com/LedLimon/quizzy/backend/internal/testutil"
)

func TestSetupHintPermissions(t *testing.T) {
	ctx := t.Context()
	pool, err := storage.Open(ctx, testutil.Postgres(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err = storage.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	testutil.TwoTeams(t, pool)
	testutil.SetupInviter(t, pool, 5000000005, -2, -3, -7)
	testutil.SetupInviter(t, pool, 5000000004)
	const connected int64 = -1000000000001
	const notAdmin = `"status":"member","can_send_messages":true`
	const noSend = `"status":"administrator","can_pin_messages":true,"can_send_messages":false`
	var sends []string
	var permissions string
	var groupCanSend bool
	var rateLimited bool
	var duringSend func()
	client := Client{BotID: 42, Membership: Membership{Token: "test", Transport: transport(func(r *http.Request) (*http.Response, error) {
		id := r.PostFormValue("chat_id")
		switch r.URL.Path {
		case "/bottest/getChat":
			return reply(fmt.Sprintf(`{"id":%s,"type":"supergroup","title":"Test","permissions":{"can_send_messages":%t}}`, id, groupCanSend))
		case "/bottest/getChatMember":
			if r.PostFormValue("user_id") != "42" {
				t.Fatal("bot has insufficient rights to check the actor")
			}
			return reply(`{"user":{"id":42,"is_bot":true},` + permissions + `}`)
		case "/bottest/sendMessage":
			if !strings.Contains(r.PostFormValue("text"), "отправлять") || strings.Contains(r.PostFormValue("text"), "закреп") {
				t.Fatal("missing instructions")
			}
			sends = append(sends, id)
			if duringSend != nil {
				duringSend()
			}
			if rateLimited {
				return &http.Response{StatusCode: 429, Body: io.NopCloser(strings.NewReader(
					`{"ok":false,"error_code":429,"parameters":{"retry_after":45}}`))}, nil
			}
			return reply(`{"message_id":83}`)
		}
		t.Fatal("unexpected Telegram request")
		return nil, nil
	})}}
	w := Updates{Pool: pool, Client: client, Teams: teams.Connector{Pool: pool, Telegram: client, Now: time.Now}}
	step := func(want bool) {
		t.Helper()
		if worked, err := w.ProcessOne(ctx); err != nil || worked != want {
			t.Fatalf("worked=%v err=%v, want %v", worked, err, want)
		}
	}
	check := func(id int64, want string) {
		t.Helper()
		var got string
		if err := pool.QueryRow(ctx, `SELECT h.status FROM telegram_setup_hint h JOIN telegram_inbox i USING(update_id)
			WHERE i.update_id=$1 AND i.status='DONE' AND h.reason='BOT_RIGHTS'`, id).Scan(&got); err != nil || got != want {
			t.Fatalf("hint %d: status=%q err=%v, want %s", id, got, err, want)
		}
	}
	setup := func(id, chatID int64, rights, want string) {
		t.Helper()
		permissions = rights
		actor := int64(5000000005)
		if chatID == -1000000000002 {
			actor = 5000000004
		}
		u := update{ID: &id, Message: &message{Text: "/setup", Chat: chat{ID: chatID, Type: "supergroup"}, From: user{ID: actor}}}
		for _, work := range []bool{true, false} {
			if err := w.save(ctx, u); err != nil {
				t.Fatal(err)
			}
			step(work)
		}
		check(id, want)
	}
	setup(1, -2, notAdmin, "SENT")
	setup(2, connected, notAdmin, "SENT")
	var paused bool
	if err := pool.QueryRow(ctx, "SELECT NOT bot_can_deliver AND bot_can_send FROM team WHERE chat_id=$1", connected).Scan(&paused); err != nil || !paused {
		t.Fatalf("delivery was not paused: %v", err)
	}
	setup(3, connected, noSend, "FAILED")
	setup(4, -2, noSend, "FAILED")
	setup(5, -2, `"status":"left","can_send_messages":true`, "FAILED")

	revoke := func(id, chatID int64) {
		t.Helper()
		if err := w.save(ctx, update{ID: &id, Bot: &memberChange{
			Chat: chat{ID: chatID, Type: "supergroup"}, Date: time.Now().Unix() + 1,
			New: member{User: user{ID: 42, IsBot: true}, Status: "kicked"},
		}}); err != nil {
			t.Fatal(err)
		}
		step(true)
	}
	rateLimited = true
	setup(6, connected, notAdmin, "PENDING")
	setup(7, -2, notAdmin, "PENDING")
	rateLimited = false
	setup(13, -2, notAdmin, "PENDING")
	revoke(8, connected)
	revoke(9, -2)
	check(7, "FAILED")
	check(13, "FAILED")
	if _, err := pool.Exec(ctx, "UPDATE telegram_setup_hint SET run_at=now() WHERE update_id=6"); err != nil {
		t.Fatal(err)
	}
	step(true)
	check(6, "FAILED")
	if _, err := pool.Exec(ctx, "UPDATE team SET status='DISCONNECTED',bot_can_send=true WHERE chat_id=$1", connected); err != nil {
		t.Fatal(err)
	}
	setup(10, connected, notAdmin, "FAILED")
	// A second worker may process the revocation after UNKNOWN was
	// committed but before the first worker receives the rate limit.
	rateLimited = true
	duringSend = func() { revoke(12, -3) }
	setup(11, -3, notAdmin, "FAILED")
	if got := strings.Join(sends, ","); got != "5000000005,5000000005,5000000005,5000000005,5000000005" {
		t.Fatalf("unexpected hint sends: %s", got)
	}
	// A 429 from a pin is also a pause for the setup hints in that chat.
	rateLimited, duringSend = false, nil
	if _, err := pool.Exec(ctx, `WITH job AS (
		INSERT INTO delivery_job(team_id,kind,dedupe_key,attempts)
		SELECT id,'REFRESH_PIN','pin:limited',1 FROM team WHERE public_key='bridges' RETURNING id
	)
	INSERT INTO delivery_attempt(job_id,attempt,chat_id,retry_at)
	SELECT id,1,-1000000000002,now()+interval '1 minute' FROM job`); err != nil {
		t.Fatal(err)
	}
	setup(14, -1000000000002, notAdmin, "PENDING")
	if _, err := pool.Exec(ctx, "UPDATE delivery_attempt SET retry_at=now()"); err != nil {
		t.Fatal(err)
	}
	step(true)
	check(14, "SENT")
	setup(15, -7, `"status":"member"`, "FAILED")
	groupCanSend = true
	setup(16, -7, `"status":"member"`, "SENT")
	setup(17, -7, `"status":"restricted","is_member":true,"can_send_messages":false`, "FAILED")
	setup(18, -7, `"status":"kicked"`, "FAILED")
}
