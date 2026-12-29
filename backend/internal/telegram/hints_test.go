package telegram

import (
	"context"
	"errors"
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

func TestSetupHints(t *testing.T) {
	ctx := t.Context()
	pool, err := storage.Open(ctx, testutil.Postgres(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err = storage.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	exec := func(sql string) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql); err != nil {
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

	testutil.SetupInviter(t, pool, 1, -1)
	var sends, checks int
	var response func() (*http.Response, error)
	worker := func() Updates {
		return Updates{
			Pool: pool,
			Teams: teams.Connector{Pool: pool, Now: time.Now, Telegram: setupCheck(func() (teams.SetupInfo, error) {
				checks++
				return teams.SetupInfo{}, teams.ErrBotRights
			})},
			Client: Client{Membership: Membership{Token: "test", Transport: transport(func(r *http.Request) (*http.Response, error) {
				if r.URL.Path != "/bottest/sendMessage" || r.PostFormValue("chat_id") != "1" ||
					!strings.Contains(r.PostFormValue("text"), "администратором") || strings.Contains(r.PostFormValue("text"), "закреп") {
					t.Fatal("wrong hint")
				}
				sends++
				// Completion and the send claim must be visible and unlocked during I/O.
				read, cancel := context.WithTimeout(ctx, time.Second)
				defer cancel()
				var id int64
				if err := pool.QueryRow(read, `
					SELECT update_id FROM telegram_inbox i JOIN telegram_setup_hint h USING(update_id)
					WHERE i.status='DONE' AND i.payload IS NULL AND h.status='UNKNOWN'
					ORDER BY update_id DESC LIMIT 1 FOR UPDATE NOWAIT`).Scan(&id); err != nil {
					t.Fatalf("send inside transaction: %v", err)
				}
				return response()
			})}},
		}
	}
	enqueue := func(id int64) {
		t.Helper()
		u := update{ID: &id, Message: &message{Text: "/setup", Chat: chat{ID: -1, Type: "group"}, From: user{ID: 1}}}
		if err := worker().save(ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	process := func(want bool) {
		t.Helper()
		if worked, err := worker().ProcessOne(ctx); err != nil || worked != want {
			t.Fatalf("worked=%v err=%v, want %v", worked, err, want)
		}
	}
	reject := func(code int) (*http.Response, error) {
		body := fmt.Sprintf(`{"ok":false,"error_code":%d,"parameters":{"retry_after":45}}`, code)
		return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body))}, nil
	}

	t.Run("rollback, stale lease and lost reply after takeover", func(t *testing.T) {
		enqueue(1)
		exec("ALTER TABLE telegram_setup_hint ADD CONSTRAINT refuse CHECK (false)")
		if worked, err := worker().ProcessOne(ctx); !worked || err == nil {
			t.Fatal("expected hint insert to fail")
		}
		exec("ALTER TABLE telegram_setup_hint DROP CONSTRAINT refuse")
		check("SELECT status='PENDING' FROM telegram_inbox WHERE update_id=1")
		exec("UPDATE telegram_inbox SET run_at=now() WHERE update_id=1")
		stale := worker()
		stale.Teams.Telegram = setupCheck(func() (teams.SetupInfo, error) {
			exec("UPDATE telegram_inbox SET attempts=attempts+1 WHERE update_id=1")
			return teams.SetupInfo{}, teams.ErrRoleRequired
		})
		if worked, err := stale.ProcessOne(ctx); err != nil || !worked || sends != 0 {
			t.Fatalf("stale worker: %v %v, sends=%d", worked, err, sends)
		}
		check("SELECT count(*)=0 FROM telegram_setup_hint")
		exec("UPDATE telegram_inbox SET lease_until=now() WHERE update_id=1")
		response = func() (*http.Response, error) {
			process(false) // a competing worker cannot see a pending send
			return nil, errors.New("connection lost after write")
		}
		process(true)
		enqueue(1)
		process(false)
		check("SELECT status='UNKNOWN' AND message_id IS NULL FROM telegram_setup_hint WHERE update_id=1")
		check("SELECT count(*)=0 FROM team")
		if sends != 1 {
			t.Fatal("duplicate send after timeout")
		}
	})

	t.Run("confirmed rejection and rate limit", func(t *testing.T) {
		beforeSends := sends
		response = func() (*http.Response, error) { return reject(403) }
		enqueue(2)
		process(true)
		check("SELECT status='FAILED' FROM telegram_setup_hint WHERE update_id=2")
		response = func() (*http.Response, error) { return reject(429) }
		enqueue(3)
		process(true)
		check("SELECT status='PENDING' AND run_at >= updated_at + interval '45 seconds' FROM telegram_setup_hint WHERE update_id=3")
		process(false)
		exec("UPDATE telegram_setup_hint SET run_at=now() WHERE update_id=3")
		before := checks
		response = func() (*http.Response, error) { return reply(`{"message_id":77}`) }
		process(true)
		check("SELECT status='SENT' AND message_id=77 FROM telegram_setup_hint WHERE update_id=3")
		if checks != before || sends != beforeSends+3 {
			t.Fatalf("replayed setup or wrong send count: checks=%d sends=%d", checks, sends)
		}
	})

	t.Run("crash after send leaves unconfirmed outcome", func(t *testing.T) {
		beforeSends := sends
		exec("ALTER TABLE telegram_setup_hint ADD CONSTRAINT refuse_result CHECK (update_id<>4 OR status<>'SENT')")
		enqueue(4)
		response = func() (*http.Response, error) { return reply(`{"message_id":88}`) }
		if worked, err := worker().ProcessOne(ctx); !worked || err == nil {
			t.Fatal("expected result commit failure")
		}
		exec("ALTER TABLE telegram_setup_hint DROP CONSTRAINT refuse_result")
		check("SELECT status='UNKNOWN' FROM telegram_setup_hint WHERE update_id=4")
		enqueue(4)
		process(false)
		if sends != beforeSends+1 {
			t.Fatalf("sent %d hints", sends)
		}
	})

	t.Run("a delayed hint cannot target a disconnected or migrated chat", func(t *testing.T) {
		before := sends
		exec(`INSERT INTO telegram_inbox(update_id,kind,status,processed_at)
			VALUES (5,'setup','DONE',now()),(6,'setup','DONE',now());
			INSERT INTO telegram_setup_hint(update_id,chat_id,reason)
			VALUES (5,-1,'ROLE_REQUIRED'),(6,-2,'ROLE_REQUIRED');
			INSERT INTO team(name,chat_id,public_key,status) VALUES ('Тест',-1,'paused','DISCONNECTED');
			INSERT INTO telegram_chat_migration(old_chat_id,new_chat_id) VALUES (-2,-3)`)
		process(true)
		process(true)
		process(false)
		check("SELECT count(*)=2 FROM telegram_setup_hint WHERE update_id IN (5,6) AND status='FAILED'")
		if sends != before {
			t.Fatal("sent a stale hint")
		}
	})
}
