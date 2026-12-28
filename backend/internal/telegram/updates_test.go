package telegram

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/LedLimon/quizzy/backend/internal/delivery"
	"github.com/LedLimon/quizzy/backend/internal/storage"
	"github.com/LedLimon/quizzy/backend/internal/teams"
	"github.com/LedLimon/quizzy/backend/internal/testutil"
)

func reply(result string) (*http.Response, error) {
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"ok":true,"result":` + result + `}`))}, nil
}

func TestConfigure(t *testing.T) {
	const endpoint = "https://example.org/telegram/webhook"
	for _, mode := range []string{"polling", "webhook", "polling with webhook"} {
		t.Run(mode, func(t *testing.T) {
			var calls int
			client := Client{Username: "quizBot", Membership: Membership{Token: "test", Transport: transport(func(r *http.Request) (*http.Response, error) {
				calls++
				if r.URL.Path == "/bottest/getMe" {
					return reply(`{"id":42,"is_bot":true,"username":"QuizBot"}`)
				}
				if mode == "webhook" {
					if r.URL.Path != "/bottest/setWebhook" || r.PostFormValue("url") != endpoint ||
						r.PostFormValue("secret_token") != "secret" || r.PostFormValue("allowed_updates") != allowedUpdates {
						t.Fatal("missing secret, route or subscriptions")
					}
					return reply("true")
				}
				if r.URL.Path != "/bottest/getWebhookInfo" {
					t.Fatal("polling tried to change the webhook")
				}
				if mode == "polling with webhook" {
					return reply(`{"url":"https://other.example.org"}`)
				}
				return reply(`{"url":""}`)
			})}}
			url := ""
			if mode == "webhook" {
				url = endpoint
			}
			err := client.Configure(t.Context(), url, "secret")
			if (err != nil) != (mode == "polling with webhook") || calls != 2 || client.BotID != 42 {
				t.Fatalf("configuration: calls=%d err=%v", calls, err)
			}
		})
	}
}

func TestInbox(t *testing.T) {
	ctx := t.Context()
	pool, err := storage.Open(ctx, testutil.Postgres(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err = storage.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	exec := func(q string) {
		t.Helper()
		if _, err := pool.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	check := func(q string) {
		t.Helper()
		var ok bool
		if err := pool.QueryRow(ctx, q).Scan(&ok); err != nil || !ok {
			t.Fatalf("%s: %v", q, err)
		}
	}
	var answered string
	client := Client{Username: "QuizBot", Membership: Membership{Token: "test", Transport: transport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/bottest/answerCallbackQuery" {
			t.Fatal("unexpected API call")
		}
		answered = r.PostFormValue("callback_query_id")
		return reply("true")
	})}}
	s := Updates{Pool: pool, Client: client}
	const setup = `{"update_id":10,"message":{"chat":{"id":-1,"type":"group"},"from":{"id":1},"text":"/setup"}}`
	const callback = `{"update_id":11,"callback_query":{"id":"q","from":{"id":2},"data":"join:1","message":{"chat":{"id":-1},"message_id":9,"text":"private text"}}}`
	send := func(method, scheme, secret, body string, want int) {
		t.Helper()
		req := httptest.NewRequest(method, scheme+"://example.org/telegram/webhook", strings.NewReader(body))
		req.Header.Set("X-Telegram-Bot-Api-Secret-Token", secret)
		w := httptest.NewRecorder()
		s.Webhook("secret")(w, req)
		if w.Code != want {
			t.Fatalf("HTTP %d, want %d", w.Code, want)
		}
	}
	t.Run("authenticate before reading or storing", func(t *testing.T) {
		send("GET", "https", "secret", setup, 405)
		send("POST", "http", "secret", setup, 403)
		send("POST", "https", "", setup, 403)
		send("POST", "https", "wrong", "{", 403)
		send("POST", "https", "wrong", setup, 403)
		for _, bad := range []string{"{", "{}", setup + setup, strings.Repeat(" ", 1<<20) + setup} {
			send("POST", "https", "secret", bad, 400)
		}
		for _, text := range []string{"private text", "/setup@OtherBot", "/setup-more"} {
			send("POST", "https", "secret", strings.Replace(setup, "/setup", text, 1), 200)
		}
		send("POST", "https", "secret", strings.Replace(setup, `"from"`, `"sender_chat":{},"from"`, 1), 200)
		check("SELECT count(*)=0 FROM telegram_inbox")
		exec("ALTER TABLE telegram_inbox ADD CONSTRAINT refuse CHECK(false)")
		send("POST", "https", "secret", setup, 503)
		exec("ALTER TABLE telegram_inbox DROP CONSTRAINT refuse")
	})

	t.Run("commit before acknowledgement, duplicates and priority", func(t *testing.T) {
		send("POST", "https", "secret", setup, 200)
		check("SELECT status='PENDING' AND attempts=0 FROM telegram_inbox WHERE update_id=10")
		send("POST", "https", "secret", callback, 200)
		send("POST", "https", "secret", callback, 200)
		check(`SELECT count(*)=2 AND bool_and(payload::text NOT LIKE '%private%') FROM telegram_inbox`)
		if ok, err := s.ProcessOne(ctx); !ok || err != nil || answered != "q" {
			t.Fatalf("callback: %v %v", ok, err)
		}
		check(`SELECT status='DONE' AND processed_at IS NOT NULL AND payload IS NULL FROM telegram_inbox WHERE update_id=11`)
	})

	t.Run("recover a crashed worker and fence late completion", func(t *testing.T) {
		exec(`UPDATE telegram_inbox SET status='PROCESSING', attempts=1,lease_until=now()+interval '1 minute' WHERE update_id=10`)
		if ok, err := s.ProcessOne(ctx); ok || err != nil {
			t.Fatal("stole a live lease")
		}
		exec(`UPDATE telegram_inbox SET lease_until=now() WHERE update_id=10`)
		s.Teams = teams.Connector{Pool: pool, Now: time.Now, Telegram: setupCheck(func() (teams.SetupInfo, error) {
			// Another worker took ownership while this one was calling Telegram.
			exec(`UPDATE telegram_inbox SET attempts=attempts+1 WHERE update_id=10`)
			return teams.SetupInfo{Title: "Group", Name: "Admin"}, nil
		})}
		if ok, err := s.ProcessOne(ctx); !ok || err != nil {
			t.Fatalf("expired lease: %v %v", ok, err)
		}
		check(`SELECT count(*)=0 FROM team`)
		check(`SELECT status='PROCESSING' AND attempts=3 FROM telegram_inbox WHERE update_id=10`)
		exec(`UPDATE telegram_inbox SET lease_until=now() WHERE update_id=10`)
		s.Teams.Telegram = setupCheck(func() (teams.SetupInfo, error) { return teams.SetupInfo{}, teams.ErrUnavailable })
		if ok, err := s.ProcessOne(ctx); !ok || !errors.Is(err, teams.ErrUnavailable) {
			t.Fatalf("retry: %v %v", ok, err)
		}
		check(`SELECT status='PENDING' AND attempts=4 AND lease_until IS NULL AND run_at>now() FROM telegram_inbox WHERE update_id=10`)
	})

	t.Run("polling only confirms persisted batches", func(t *testing.T) {
		offset := "0"
		s.Client.Transport = transport(func(r *http.Request) (*http.Response, error) {
			if r.URL.Path != "/bottest/getUpdates" || r.PostFormValue("offset") != offset ||
				r.PostFormValue("timeout") == "0" || r.PostFormValue("allowed_updates") != `["message","callback_query","chat_member","my_chat_member"]` {
				t.Fatal("invalid poll request")
			}
			if offset == "13" {
				return reply("[]")
			}
			return reply("[" + callback + "," + strings.Replace(callback, "11", "12", 1) + "]")
		})
		exec(`ALTER TABLE telegram_inbox ADD CONSTRAINT refuse CHECK(update_id<>12)`)
		if next, err := s.pollOnce(ctx, 0); err == nil || next != 0 {
			t.Fatal("acknowledged a failed insert")
		}
		exec(`ALTER TABLE telegram_inbox DROP CONSTRAINT refuse`)
		if next, err := s.pollOnce(ctx, 0); err != nil || next != 13 {
			t.Fatalf("offset=%d err=%v", next, err)
		}
		check(`SELECT count(*)=3 FROM telegram_inbox`)
		// Redelivery of an inaccessible button queues only the saved reply.
		// The failed batch and its retry must not queue two more attempts.
		check(`SELECT status='PENDING' AND attempts=1 AND payload ? 'Answer'
			AND NOT payload ? 'Data' AND payload::text NOT LIKE '%private%' FROM telegram_inbox WHERE update_id=11`)
		answered = ""
		if ok, err := (Updates{Pool: pool, Client: client}).ProcessOne(ctx); !ok || err != nil || answered != "q" {
			t.Fatalf("replayed callback: %v %v %q", ok, err, answered)
		}
		check(`SELECT status='DONE' AND attempts=2 AND payload IS NULL FROM telegram_inbox WHERE update_id=11`)
		offset = "13"
		if _, err := s.pollOnce(ctx, 13); err != nil {
			t.Fatal(err)
		}
	})
}

type setupCheck func() (teams.SetupInfo, error)

func (f setupCheck) CheckSetup(context.Context, int64, int64) (teams.SetupInfo, error) { return f() }
func (setupCheck) IsMember(context.Context, int64, int64) (bool, error)                { return false, unavailable }

func TestInboxRechecksSetupAfterMigration(t *testing.T) {
	ctx := t.Context()
	pool, err := storage.Open(ctx, testutil.Postgres(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err = storage.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	var checked []string
	var hints int
	client := Client{BotID: 42, Membership: Membership{Token: "test", Transport: transport(func(r *http.Request) (*http.Response, error) {
		id := r.PostFormValue("chat_id")
		switch r.URL.Path {
		case "/bottest/getChat":
			checked = append(checked, id)
			if id == "-1" {
				err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { return teams.MigrateChat(ctx, tx, -1, -2) })
				if err != nil {
					t.Fatal(err)
				}
				return reply(`{"id":-1,"type":"group","title":"Old"}`)
			}
			return reply(`{"id":-2,"type":"supergroup","title":"New"}`)
		case "/bottest/getChatMember":
			if r.PostFormValue("user_id") == "42" {
				return reply(`{"user":{"id":42,"is_bot":true},"status":"administrator","can_pin_messages":true}`)
			}
			if id == "-1" {
				return reply(`{"user":{"id":1,"first_name":"Former admin"},"status":"creator"}`)
			}
			return reply(`{"user":{"id":1,"first_name":"Former admin"},"status":"member"}`)
		case "/bottest/sendMessage":
			if id != "-2" || !strings.Contains(r.PostFormValue("text"), "администратора") {
				t.Fatal("sent rejection to the wrong chat")
			}
			hints++
			return reply(`{"message_id":88}`)
		}
		return nil, errors.New("unexpected request")
	})}}
	worker := func() Updates {
		return Updates{Pool: pool, Client: client, Teams: teams.Connector{Pool: pool, Telegram: client, Now: time.Now, Delivery: delivery.Queue{}}}
	}
	id := int64(11)
	if err := worker().save(ctx, update{ID: &id, Message: &message{Text: "/setup", Chat: chat{ID: -1, Type: "group"}, From: user{ID: 1}}}); err != nil {
		t.Fatal(err)
	}
	var moved *teams.ChatMigrated
	if worked, err := worker().ProcessOne(ctx); !worked || !errors.As(err, &moved) || moved.NewID != -2 {
		t.Fatalf("stale setup: %v %v", worked, err)
	}
	if _, err := pool.Exec(ctx, "UPDATE telegram_inbox SET run_at=now()"); err != nil {
		t.Fatal(err)
	}
	if worked, err := worker().ProcessOne(ctx); !worked || err != nil {
		t.Fatalf("new setup checks: %v %v", worked, err)
	}
	var noGrant bool
	if err := pool.QueryRow(ctx, "SELECT NOT EXISTS(SELECT FROM team) AND NOT EXISTS(SELECT FROM delivery_job)").Scan(&noGrant); err != nil ||
		!noGrant || hints != 1 || strings.Join(checked, ",") != "-1,-2" {
		t.Fatalf("no grant=%v checks=%v hints=%d err=%v", noGrant, checked, hints, err)
	}
}
