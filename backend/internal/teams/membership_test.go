package teams_test

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/LedLimon/quizzy/backend/internal/config"
	"github.com/LedLimon/quizzy/backend/internal/delivery"
	"github.com/LedLimon/quizzy/backend/internal/teams"
	"github.com/LedLimon/quizzy/backend/internal/telegram"
	"github.com/LedLimon/quizzy/backend/internal/testutil"
)

const northChat = -1000000000001

func (f fixture) apply(t *testing.T, run func(context.Context, pgx.Tx) error) {
	t.Helper()
	ctx := t.Context()
	if err := pgx.BeginFunc(ctx, f.pool, func(tx pgx.Tx) error { return run(ctx, tx) }); err != nil {
		t.Fatal(err)
	}
}

func (f fixture) checkMember(t *testing.T, id, want string) {
	t.Helper()
	got := f.scalar(t, "SELECT role || ':' || active::text FROM team_member WHERE id=$1", id)
	if got != want {
		t.Fatalf("member %s: got %s, want %s", id, got, want)
	}
}

func TestDelayedDeparture(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	access := f.sessions.Teams
	now := access.Now()
	leave := now.Add(-time.Minute).Unix()
	const admin = "00000000-0000-4000-8000-000000000005"
	adminID := f.scalar(t, "SELECT id FROM team_member WHERE team_id=$1 AND user_id=$2", testutil.North, admin)

	for _, person := range []struct {
		user, member string
		telegramID   int64
	}{
		{testutil.Dima, northDima, testutil.DimaTelegram},
		{admin, adminID, 5000000005},
	} {
		if _, err := access.RequireAccess(ctx, testutil.North, person.user, teams.Participate); err != nil {
			t.Fatal(err)
		}
		f.apply(t, func(ctx context.Context, tx pgx.Tx) error {
			return teams.Depart(ctx, tx, northChat, person.telegramID, leave)
		})
		f.checkMember(t, person.member, "PLAYER:true")
		if _, err := access.RequireAccess(ctx, testutil.North, person.user, teams.ManageTeam); !errors.Is(err, teams.ErrRoleRequired) {
			t.Fatalf("management still available: %v", err)
		}
	}
	f.checkMember(t, bridgesDima, "PLAYER:true")
	api := &bot{pin: true, status: map[string]string{"1": "creator"}}
	c := teams.Connector{Pool: f.pool, Telegram: telegram.Client{BotID: 42, Membership: telegram.Membership{Token: "fake", Transport: api}},
		Delivery: delivery.Queue{}, Now: access.Now}
	if team, err := c.Setup(ctx, northChat, 1); err != nil || team.ID != testutil.North {
		t.Fatalf("admin recovery: %+v %v", team, err)
	}
	if got := f.scalar(t, "SELECT count(*)::text FROM audit_log WHERE action='ADMIN_RECOVERED' AND team_id=$1", testutil.North); got != "1" {
		t.Fatalf("recovery audits: %s", got)
	}
}

func TestOlderNegativeCheckAfterFreshLogin(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	early := f.sessions.Teams
	early.Now = func() time.Time { return f.sessions.Now().Add(-time.Minute) }
	early.Members = absent{}
	old, err := early.CheckLink(ctx, "north", testutil.DimaTelegram)
	if err != nil {
		t.Fatal(err)
	}
	fresh, err := f.sessions.Teams.CheckLink(ctx, "north", testutil.DimaTelegram)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range []teams.Link{fresh, old} {
		f.apply(t, func(ctx context.Context, tx pgx.Tx) error {
			_, err := l.Apply(ctx, tx)
			return err
		})
	}
	f.checkMember(t, northDima, "PLAYER:true")
	f.checkMember(t, bridgesDima, "PLAYER:true")
}

type absent struct{}

func (absent) IsMember(context.Context, int64, int64) (bool, error) { return false, nil }

func TestReentryAndNewRoleSurviveOlderDeparture(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	access := f.sessions.Teams
	leave := access.Now().Unix() - 10
	depart := func(date int64) {
		t.Helper()
		f.apply(t, func(ctx context.Context, tx pgx.Tx) error {
			return teams.Depart(ctx, tx, northChat, testutil.DimaTelegram, date)
		})
	}
	depart(leave)
	f.checkMember(t, northDima, "PLAYER:false")
	link, err := access.CheckLink(ctx, "north", testutil.DimaTelegram)
	if err != nil {
		t.Fatal(err)
	}
	f.apply(t, func(ctx context.Context, tx pgx.Tx) error {
		id, err := link.Apply(ctx, tx)
		if id == nil || *id != testutil.North {
			t.Fatal("fresh login did not restore membership")
		}
		return err
	})
	f.checkMember(t, northDima, "PLAYER:true")
	version := f.scalar(t, "SELECT version::text FROM team_member WHERE id=$1", northDima)
	f.admin.call(t, "PATCH", north+"members/"+northDima, fmt.Sprintf(`{"role":"CAPTAIN","expectedVersion":%s}`, version), 200, "")
	depart(leave)
	depart(leave + 1)
	f.checkMember(t, northDima, "CAPTAIN:true")
	depart(leave + 11)
	f.checkMember(t, northDima, "PLAYER:false")
	f.checkMember(t, bridgesDima, "PLAYER:true")
}

func TestMembershipEventOrder(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	access := f.sessions.Teams
	at := access.Now().Unix()
	inbox := telegram.Updates{Pool: f.pool}
	event := func(id, date int64, from, to string, want bool) {
		t.Helper()
		body := fmt.Sprintf(`{"update_id":%d,"chat_member":{"chat":{"id":%d,"type":"supergroup"},"date":%d,
			"old_chat_member":{"user":{"id":%d},"status":"%s"},
			"new_chat_member":{"user":{"id":%d},"status":"%s"}}}`,
			id, northChat, date, testutil.DimaTelegram, from, testutil.DimaTelegram, to)
		req := httptest.NewRequest("POST", "https://example.org/telegram/webhook", strings.NewReader(body))
		req.Header.Set("X-Telegram-Bot-Api-Secret-Token", "secret")
		w := httptest.NewRecorder()
		inbox.Webhook("secret")(w, req)
		if ok, err := inbox.ProcessOne(ctx); err != nil || ok != want || w.Code != 200 {
			t.Fatalf("update %d: HTTP %d processed=%v err=%v", id, w.Code, ok, err)
		}
	}
	// A later explicit promotion survives an older departure, even though
	// this membership had no new link login.
	f.admin.call(t, "PATCH", north+"members/"+northDima, `{"role":"ADMIN","expectedVersion":1}`, 200, "")
	event(1, at-1, "member", "left", true)
	event(2, at, "member", "administrator", false)
	f.checkMember(t, northDima, "ADMIN:true")

	// The join arrives first. It proves an intervening absence. A positive
	// check in the same second keeps the player, never the former role.
	access.Now = func() time.Time { return time.Unix(at+1, 0) }
	if _, err := access.RequireAccess(ctx, testutil.North, testutil.Dima, teams.Participate); err != nil {
		t.Fatal(err)
	}
	event(5, at+1, "left", "member", true)
	f.checkMember(t, northDima, "PLAYER:true")
	event(4, at+1, "member", "left", true)
	event(5, at+1, "left", "member", false)
	f.checkMember(t, northDima, "PLAYER:true")
	event(6, at+1, "member", "kicked", true)
	f.checkMember(t, northDima, "PLAYER:false")
	event(7, at+2, "kicked", "member", true)
	f.checkMember(t, northDima, "PLAYER:false")
	f.checkMember(t, bridgesDima, "PLAYER:true")
}

func TestFirstSetupDuringMigration(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	env := map[string]string{"DATABASE_URL": "postgres://localhost/test", "DEFAULT_TIME_ZONE": "Asia/Yekaterinburg"}
	cfg, err := config.Load(func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	api := &bot{pin: true, status: map[string]string{"1": "creator"}}
	client := telegram.Client{Membership: telegram.Membership{Token: "fake", Transport: api}, BotID: 42}
	connector := func() teams.Connector {
		return teams.Connector{Pool: f.pool, Telegram: client, Delivery: delivery.Queue{}, Now: f.sessions.Now, DefaultTimeZone: cfg.DefaultTimeZone}
	}
	stale, err := connector().PrepareSetup(ctx, -100, 1)
	if err != nil {
		t.Fatal(err)
	}
	migrate := func(ctx context.Context, tx pgx.Tx) error { return teams.MigrateChat(ctx, tx, -100, -101) }
	f.apply(t, migrate)
	err = pgx.BeginFunc(ctx, f.pool, func(tx pgx.Tx) error {
		_, err := stale.Apply(ctx, tx)
		return err
	})
	if !errors.Is(err, teams.ErrNotFound) {
		t.Fatalf("stale authorization: %v", err)
	}
	team, err := connector().Setup(ctx, -101, 1)
	if err != nil {
		t.Fatal(err)
	}
	f.apply(t, migrate)
	cfg.DefaultTimeZone = time.UTC
	if replay, err := connector().Setup(ctx, -101, 1); err != nil || team != replay {
		t.Fatalf("migration replay: %+v %v", replay, err)
	}
	if _, err := connector().Setup(ctx, -100, 1); !errors.Is(err, teams.ErrNotFound) {
		t.Fatalf("retired chat reused: %v", err)
	}
	if zone := f.scalar(t, "SELECT time_zone FROM team WHERE id=$1", team.ID); zone != "Asia/Yekaterinburg" {
		t.Fatalf("configured time zone lost: %s", zone)
	}
	for _, pair := range [][2]int64{{-100, -102}, {-102, -101}, {-101, -102}, {northChat, -1000000000002}} {
		err := pgx.BeginFunc(ctx, f.pool, func(tx pgx.Tx) error { return teams.MigrateChat(ctx, tx, pair[0], pair[1]) })
		if !errors.Is(err, teams.ErrChatConflict) {
			t.Errorf("conflicting migration %v: %v", pair, err)
		}
	}
	for _, query := range []string{
		"SELECT count(*)::text FROM team WHERE chat_id IN (-100,-101)",
		"SELECT count(*)::text FROM team_member WHERE team_id=(SELECT id FROM team WHERE chat_id=-101) AND active AND role='ADMIN'",
		"SELECT count(*)::text FROM delivery_job WHERE kind='REFRESH_PIN'",
	} {
		if count := f.scalar(t, query); count != "1" {
			t.Errorf("%s: got %s", query, count)
		}
	}
}
