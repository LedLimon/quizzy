package teams_test

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/LedLimon/quizzy/backend/internal/delivery"
	"github.com/LedLimon/quizzy/backend/internal/teams"
	"github.com/LedLimon/quizzy/backend/internal/telegram"
	"github.com/LedLimon/quizzy/backend/internal/testutil"
)

func TestMigrationInbox(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	testutil.SetupInviter(t, f.pool, 1, -101)
	api := &bot{status: map[string]string{"1": "creator", "2": "creator"}}
	client := telegram.Client{BotID: 42, Membership: telegram.Membership{Token: "fake", Transport: api}}
	c := teams.Connector{Pool: f.pool, Telegram: client, Now: f.sessions.Now}
	w := telegram.Updates{Pool: f.pool, Client: client, Teams: c, MiniAppURL: "https://t.me/QuizBot/quiz"}
	post := func(t *testing.T, id int, message string) {
		t.Helper()
		body := fmt.Sprintf(`{"update_id":%d,"message":%s}`, id, message)
		r := httptest.NewRequest("POST", "https://example.org/telegram/webhook", strings.NewReader(body))
		r.Header.Set("X-Telegram-Bot-Api-Secret-Token", "test")
		rec := httptest.NewRecorder()
		w.Webhook("test")(rec, r)
		if rec.Code != 200 {
			t.Fatal(rec.Code)
		}
	}
	step := func(t *testing.T, want bool) {
		t.Helper()
		if worked, err := w.ProcessOne(ctx); err != nil || worked != want {
			t.Fatalf("worked=%v err=%v, want %v", worked, err, want)
		}
	}
	check := func(t *testing.T, query string, args ...any) {
		t.Helper()
		var ok bool
		if err := f.pool.QueryRow(ctx, query, args...).Scan(&ok); err != nil || !ok {
			t.Fatalf("%s: %v", query, err)
		}
	}
	command := func(chat int64) string {
		return fmt.Sprintf(`{"chat":{"id":%d,"type":"supergroup"},"from":{"id":1},"text":"/setup"}`, chat)
	}
	move := func(from, to int64) string {
		return fmt.Sprintf(`{"chat":{"id":%d,"type":"supergroup"},"migrate_from_chat_id":%d}`, to, from)
	}

	t.Run("late migration discards only an unused first setup", func(t *testing.T) {
		f.exec(t, "INSERT INTO team_settings(team_id,capacity) VALUES ($1,17)", testutil.North)
		post(t, 12, command(-101))
		step(t, true)
		temp := f.scalar(t, "SELECT id FROM team WHERE chat_id=-101")
		temporary := f.snapshot(t, -101)
		if err := temporary.Save(ctx, f.pool, []teams.Participant{{ID: 91, Name: "Из временного списка"}}); err != nil {
			t.Fatal(err)
		}
		f.apply(t, func(ctx context.Context, tx pgx.Tx) error {
			return teams.MembershipChange(ctx, tx, -101, 92, f.sessions.Now().Unix(), 9, false)
		})
		post(t, 11, move(northChat, -101))
		step(t, true)
		post(t, 10, fmt.Sprintf(`{"chat":{"id":%d,"type":"group"},"migrate_to_chat_id":-101}`, northChat))
		step(t, true)
		check(t, `SELECT t.id=$1 AND t.public_key='north' AND t.status='ACTIVE' AND s.capacity=17
			AND t.migrated_from_chat_id=$2 AND t.version=2
			FROM team t JOIN team_settings s ON t.id=s.team_id WHERE t.chat_id=-101`, testutil.North, northChat)
		check(t, `SELECT count(*)=1 AND bool_and(u.telegram_user_id=5000000005)
			FROM team_member m JOIN app_user u ON u.id=m.user_id WHERE m.team_id=$1 AND m.role='ADMIN'`, testutil.North)
		check(t, `SELECT NOT EXISTS(SELECT FROM team WHERE id=$1 OR chat_id=$2)
			AND NOT EXISTS(SELECT FROM delivery_job WHERE team_id=$1)
			AND NOT EXISTS(SELECT FROM team_member WHERE team_id=$1)`, temp, northChat)
		check(t, "SELECT count(*)=3 AND bool_and(status='DONE') FROM telegram_inbox WHERE update_id BETWEEN 10 AND 12")
		if err := temporary.Save(ctx, f.pool, []teams.Participant{{ID: 93, Name: "Поздняя страница"}}); !errors.Is(err, teams.ErrNotFound) {
			t.Fatalf("stale destination page: %v", err)
		}
		if err := f.snapshot(t, -101).Save(ctx, f.pool, []teams.Participant{{ID: 92, Name: "Вышел"}}); err != nil {
			t.Fatal(err)
		}
		for _, user := range []int64{91, 92, 93} {
			f.checkActive(t, user, "0")
		}
	})

	t.Run("processing lease reserves both chats and invalidates a prepared grant", func(t *testing.T) {
		const old = -1000000000002
		f.exec(t, "UPDATE team_member SET active=false,role='PLAYER' WHERE team_id=$1 AND role='ADMIN'", testutil.Bridges)
		stale, err := c.PrepareSetup(ctx, -102, 2)
		if err != nil {
			t.Fatal(err)
		}
		rejectStale := func() {
			t.Helper()
			err := pgx.BeginFunc(ctx, f.pool, func(tx pgx.Tx) error {
				_, err := stale.Apply(ctx, tx)
				return err
			})
			if !errors.Is(err, teams.ErrUnavailable) {
				t.Fatalf("pre-migration grant: %v", err)
			}
		}
		post(t, 21, move(old, -102))
		f.exec(t, `UPDATE telegram_inbox SET status='PROCESSING',attempts=1,
			lease_until=now()+interval '1 minute' WHERE update_id=21`)
		post(t, 22, command(-102))
		step(t, false)
		rejectStale()
		check(t, "SELECT status='PENDING' AND attempts=0 FROM telegram_inbox WHERE update_id=22")
		check(t, "SELECT NOT EXISTS(SELECT FROM team WHERE chat_id=-102)")
		f.exec(t, "UPDATE telegram_inbox SET lease_until=now() WHERE update_id=21")
		step(t, true)
		rejectStale()
		step(t, true)
		check(t, `SELECT t.id=$1 AND u.telegram_user_id=1 FROM team t
			JOIN team_member m ON m.team_id=t.id JOIN app_user u ON u.id=m.user_id
			WHERE t.chat_id=-102 AND m.role='ADMIN' AND m.active`, testutil.Bridges)
		check(t, "SELECT count(*)=1 FROM audit_log WHERE team_id=$1 AND action='ADMIN_RECOVERED'", testutil.Bridges)
	})

	t.Run("independent settings and an attempted pin each require manual resolution", func(t *testing.T) {
		for i, dst := range []int64{-103, -104} {
			src := dst - 100
			original, err := c.Setup(ctx, src, 1)
			if err != nil {
				t.Fatal(err)
			}
			other, err := c.Setup(ctx, dst, 2)
			if err != nil {
				t.Fatal(err)
			}
			f.exec(t, "INSERT INTO team_settings(team_id,capacity) VALUES ($1,11)", original.ID)
			if i == 0 {
				f.exec(t, "INSERT INTO team_settings(team_id,capacity) VALUES ($1,14)", other.ID)
			} else {
				f.exec(t, `INSERT INTO delivery_job(team_id,kind,dedupe_key,status,attempts,last_error)
					VALUES ($1,'REFRESH_PIN','attempted','UNKNOWN',1,'timeout')`, other.ID)
			}
			id := 30 + 3*i
			post(t, id, move(src, dst))
			step(t, true)
			post(t, id+1, move(src, dst))
			step(t, true)
			post(t, id+2, command(dst))
			step(t, true)
			step(t, false)
			check(t, `SELECT count(*)=3 AND bool_and(status='DONE' AND attempts=1)
				FROM telegram_inbox WHERE update_id BETWEEN $1 AND $2`, id, id+2)
			check(t, `SELECT count(*)=1 FROM telegram_chat_conflict WHERE old_chat_id=$1 AND new_chat_id=$2`, src, dst)
			check(t, `SELECT count(*)=2 AND bool_and(t.status='CHAT_CONFLICT' AND NOT t.bot_can_deliver
				AND NOT t.bot_can_send AND t.migrated_from_chat_id IS NULL AND m.role='ADMIN')
				FROM team t JOIN team_member m ON m.team_id=t.id
				WHERE (t.id,t.chat_id) IN (($1,$2),($3,$4))`, original.ID, src, other.ID, dst)
			if i == 0 {
				check(t, `SELECT count(*)=2 FROM team_settings WHERE (team_id,capacity) IN (($1,11),($2,14))`,
					original.ID, other.ID)
			} else {
				check(t, "SELECT status='UNKNOWN' AND attempts=1 FROM delivery_job WHERE team_id=$1", other.ID)
			}
			if _, err := c.Setup(ctx, dst, 2); !errors.Is(err, teams.ErrChatConflict) {
				t.Fatalf("setup bypassed conflict: %v", err)
			}
		}
		if worked, err := (delivery.Worker{Pool: f.pool}).RunOnce(ctx); worked || err != nil {
			t.Fatalf("disputed delivery: worked=%v err=%v", worked, err)
		}
	})
}
