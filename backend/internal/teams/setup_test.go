package teams_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/LedLimon/quizzy/backend/internal/delivery"
	"github.com/LedLimon/quizzy/backend/internal/storage"
	"github.com/LedLimon/quizzy/backend/internal/teams"
	"github.com/LedLimon/quizzy/backend/internal/telegram"
	"github.com/LedLimon/quizzy/backend/internal/testutil"
	"github.com/LedLimon/quizzy/backend/migrations"
)

// The real Telegram adapter runs against a local transport, including reads.
type bot struct {
	pin    bool
	status map[string]string
}

func (b *bot) RoundTrip(r *http.Request) (*http.Response, error) {
	var result string
	switch r.URL.Path {
	case "/botfake/getChat":
		result = fmt.Sprintf(`{"id":%s,"type":"supergroup","title":"Север"}`, r.PostFormValue("chat_id"))
	case "/botfake/getChatMember":
		id := r.PostFormValue("user_id")
		if id == "42" {
			result = fmt.Sprintf(`{"user":{"id":42,"is_bot":true},"status":"administrator","can_pin_messages":%t}`, b.pin)
		} else {
			status := b.status[id]
			if status == "" {
				return nil, errors.New("unavailable")
			}
			result = fmt.Sprintf(`{"user":{"id":%s,"first_name":"Саша"},"status":"%s"}`, id, status)
		}
	default:
		return nil, errors.New("unexpected request")
	}
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"ok":true,"result":` + result + "}"))}, nil
}

func TestSetup(t *testing.T) {
	ctx := t.Context()
	pool, err := storage.Open(ctx, testutil.Postgres(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	exec := func(q string) {
		t.Helper()
		if _, err := pool.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	check := func(q string, args ...any) {
		t.Helper()
		var ok bool
		if err := pool.QueryRow(ctx, q, args...).Scan(&ok); err != nil || !ok {
			t.Fatalf("failed %s: %v", q, err)
		}
	}
	// Upgrade a populated database from main. TestApplication covers fresh installs.
	db := stdlib.OpenDBFromPool(pool)
	defer db.Close()
	provider, err := goose.NewProvider(goose.DialectPostgres, db, migrations.Files)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(ctx, 6); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO team(chat_id,public_key,name) VALUES (-99,'existing','Existing')`)
	if _, err := provider.UpTo(ctx, 13); err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE team SET migrated_from_chat_id=-98 WHERE chat_id=-99`)
	if err := storage.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	check(`SELECT bot_can_deliver FROM team WHERE public_key='existing' AND chat_id=-99`)
	check(`SELECT new_chat_id=-99 FROM telegram_chat_migration WHERE old_chat_id=-98`)

	api := &bot{pin: true, status: map[string]string{"1": "creator", "2": "administrator", "3": "member", "4": "administrator"}}
	client := telegram.Client{Membership: telegram.Membership{Token: "fake", Transport: api}, BotID: 42, Username: "QuizBot"}
	now := int64(100)
	clock := func() time.Time { return time.Unix(now, 0) }
	c := teams.Connector{Pool: pool, Telegram: client, Delivery: delivery.Queue{}, Now: clock}
	inbox := telegram.Updates{Pool: pool, Client: client, Teams: c}
	update := func(id int64, data string) {
		t.Helper()
		body := fmt.Sprintf(`{"update_id":%d,%s}`, id, data)
		req := httptest.NewRequest("POST", "https://example.org/telegram/webhook", strings.NewReader(body))
		req.Header.Set("X-Telegram-Bot-Api-Secret-Token", "secret")
		w := httptest.NewRecorder()
		inbox.Webhook("secret")(w, req)
		if w.Code != 200 {
			t.Fatalf("webhook status %d", w.Code)
		}
	}
	process := func(want bool) {
		t.Helper()
		if worked, err := inbox.ProcessOne(ctx); err != nil || worked != want {
			t.Fatalf("worked=%v err=%v", worked, err)
		}
	}
	setup := func(chat, actor int64, want error) teams.Team {
		t.Helper()
		team, err := c.Setup(ctx, chat, actor)
		if !errors.Is(err, want) || err != nil && team != (teams.Team{}) {
			t.Fatalf("setup(%d,%d): got %+v %v, want %v", chat, actor, team, err, want)
		}
		return team
	}

	t.Run("only verified group admins and bots with pin rights", func(t *testing.T) {
		setup(1, 1, teams.ErrRoleRequired)
		setup(-1, 3, teams.ErrRoleRequired)
		api.pin = false
		setup(-1, 1, teams.ErrBotRights)
		api.pin = true
		check("SELECT count(*)=0 FROM team_member")
		check("SELECT count(*)=0 FROM delivery_job")
	})

	const command = `"message":{"chat":{"id":-1,"type":"group"},"from":{"id":1},"text":"/setup@quizbot"}`
	update(1, command)
	update(1, command)
	t.Run("pin request and completion roll back with setup", func(t *testing.T) {
		exec("ALTER TABLE delivery_job ADD CONSTRAINT refuse_pin CHECK (false)")
		if worked, err := inbox.ProcessOne(ctx); !worked || err == nil {
			t.Fatal("expected a failed pin request")
		}
		check("SELECT count(*)=0 FROM team WHERE chat_id=-1")
		check("SELECT count(*)=0 FROM team_member")
		check("SELECT status='PENDING' AND attempts=1 AND payload IS NOT NULL FROM telegram_inbox WHERE update_id=1")
		exec("ALTER TABLE delivery_job DROP CONSTRAINT refuse_pin")
		exec("UPDATE telegram_inbox SET run_at=now() WHERE update_id=1")
	})
	process(true)
	update(1, command)
	process(false)
	north := setup(-1, 1, nil)
	bridges := setup(-2, 1, nil)
	if north.ID == bridges.ID || north.PublicKey == bridges.PublicKey || setup(-2, 1, nil) != bridges {
		t.Fatal("wrong team on replay")
	}
	check(`SELECT count(*)=2 AND count(DISTINCT user_id)=1 FROM team_member WHERE active AND role='ADMIN'`)
	check(`SELECT count(*)=2 AND count(DISTINCT team_id)=2 FROM delivery_job
		WHERE kind='REFRESH_PIN' AND payload->>'revision'='1' AND payload->>'reason'='setup'`)
	check(`SELECT count(*)=0 FROM audit_log`)
	check(`SELECT attempts=2 AND status='DONE' AND payload IS NULL FROM telegram_inbox WHERE update_id=1`)

	t.Run("both migration messages keep membership and pin", func(t *testing.T) {
		update(2, `"message":{"chat":{"id":-1,"type":"group"},"migrate_to_chat_id":-1000000000001}`)
		update(3, `"message":{"chat":{"id":-1000000000001,"type":"supergroup"},"migrate_from_chat_id":-1}`)
		process(true)
		process(true)
		moved := setup(-1000000000001, 1, nil)
		if moved.ID != north.ID || moved.PublicKey != north.PublicKey {
			t.Fatal("lost team identity")
		}
		setup(-1, 1, teams.ErrNotFound)
		check(`SELECT count(*)=1 FROM delivery_job WHERE team_id=$1`, north.ID)
	})

	t.Run("lost bot rights pause only that chat and stale updates cannot undo recovery", func(t *testing.T) {
		lost := `"my_chat_member":{"chat":{"id":-2,"type":"group"},"date":101,"new_chat_member":{"user":{"id":42,"is_bot":true},"status":"member"}}`
		update(4, lost)
		process(true)
		var sent []string
		worker := delivery.Worker{Pool: pool, Prepare: func(_ context.Context, j delivery.Job) (delivery.Request, error) {
			return delivery.Request{Send: func(context.Context) (int64, error) { sent = append(sent, j.TeamID); return 77, nil }}, nil
		}}
		for _, want := range []bool{true, false} {
			if got, err := worker.RunOnce(ctx); got != want || err != nil {
				t.Fatalf("delivery: %v %v", got, err)
			}
		}
		if len(sent) != 1 || sent[0] != north.ID {
			t.Fatal("sent to paused team")
		}
		update(6, `"my_chat_member":{"chat":{"id":-2,"type":"group"},"date":102,"new_chat_member":{"user":{"id":42,"is_bot":true},"status":"administrator","can_pin_messages":true}}`)
		process(true)
		update(5, lost)
		process(true)
		if _, err := worker.RunOnce(ctx); err != nil || len(sent) != 2 || sent[1] != bridges.ID {
			t.Fatalf("bot rights not restored: %v", err)
		}
	})

	t.Run("Telegram admin cannot take over an active team", func(t *testing.T) {
		now = 103
		api.pin = false
		setup(-2, 1, teams.ErrBotRights)
		check("SELECT NOT bot_can_deliver FROM team WHERE id=$1", bridges.ID)
		now++
		api.pin = true
		setup(-2, 1, nil)
		check("SELECT bot_can_deliver FROM team WHERE id=$1", bridges.ID)
		api.status["1"] = "member"
		setup(-2, 2, teams.ErrAdminExists)
		delete(api.status, "1")
		setup(-2, 2, teams.ErrUnavailable)
		check(`SELECT count(*)=0 FROM app_user WHERE telegram_user_id=2`)
		check(`SELECT count(*)=0 FROM audit_log`)
		api.status["1"] = "creator"
	})

	t.Run("departure is scoped and recovery requires a committed audit", func(t *testing.T) {
		replay, err := c.PrepareSetup(ctx, -2, 1)
		if err != nil {
			t.Fatal(err)
		}
		update(7, `"chat_member":{"chat":{"id":-2,"type":"group"},"date":110,"new_chat_member":{"user":{"id":1},"status":"left"}}`)
		process(true)
		err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			_, err := replay.Apply(ctx, tx)
			return err
		})
		if !errors.Is(err, teams.ErrUnavailable) {
			t.Fatalf("stale setup after departure: %v", err)
		}
		check(`SELECT NOT active AND role='PLAYER' FROM team_member WHERE team_id=$1`, bridges.ID)
		check(`SELECT active AND role='ADMIN' FROM team_member WHERE team_id=$1`, north.ID)
		setup(-2, 3, teams.ErrRoleRequired)
		exec(`ALTER TABLE audit_log ADD CONSTRAINT test_failure CHECK (false)`)
		if _, err := c.Setup(ctx, -2, 2); err == nil {
			t.Fatal("granted without audit")
		}
		check(`SELECT count(*)=0 FROM team_member WHERE team_id=$1 AND active`, bridges.ID)
		exec(`ALTER TABLE audit_log DROP CONSTRAINT test_failure`)
		// Both contenders pass Telegram's checks, but only one may commit.
		results := make(chan error, 2)
		for _, actor := range []int64{2, 4} {
			go func() { _, err := c.Setup(ctx, -2, actor); results <- err }()
		}
		a, b := <-results, <-results
		if !(a == nil && errors.Is(b, teams.ErrAdminExists) || b == nil && errors.Is(a, teams.ErrAdminExists)) {
			t.Fatalf("competing recoveries: %v, %v", a, b)
		}
		check(`SELECT count(*)=1 FROM team_member WHERE team_id=$1 AND active AND role='ADMIN'`, bridges.ID)
		check(`SELECT count(*)=1 FROM audit_log a JOIN team_member m ON m.id=a.entity_id
			WHERE a.team_id=$1 AND m.team_id=$1 AND a.actor_id=m.user_id AND a.action='ADMIN_RECOVERED'
			AND a.changes='{"role":"ADMIN","active":true}'`, bridges.ID)
	})

	t.Run("missed departure verified outside transaction", func(t *testing.T) {
		api.status["1"] = "left"
		if setup(-1000000000001, 2, nil).ID != north.ID {
			t.Fatal("lost team")
		}
		setup(-1000000000001, 2, nil)
		check(`SELECT count(*)=1 FROM audit_log WHERE team_id=$1`, north.ID)
		check(`SELECT count(*)=2 FROM delivery_job`)
	})
}
