package app_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/LedLimon/quizzy/backend/internal/app"
	"github.com/LedLimon/quizzy/backend/internal/config"
	"github.com/LedLimon/quizzy/backend/internal/storage"
	"github.com/LedLimon/quizzy/backend/internal/telegram"
	"github.com/LedLimon/quizzy/backend/internal/testutil"
)

func TestConfiguredMiniAppLink(t *testing.T) {
	for _, username := range []string{"@Quizzy_bot", "Quizzy_bot"} {
		env := map[string]string{
			"DATABASE_URL":          "postgres://localhost/test",
			"TELEGRAM_BOT_USERNAME": username,
			"MINI_APP_SHORT_NAME":   "test_quiz",
		}
		cfg, err := config.Load(func(k string) string { return env[k] })
		if err != nil {
			t.Fatal(err)
		}
		if cfg.TelegramBotUsername != "Quizzy_bot" || cfg.MiniAppURL() != "https://t.me/Quizzy_bot/test_quiz" {
			t.Fatalf("invalid bot name or URL: %q %q", cfg.TelegramBotUsername, cfg.MiniAppURL())
		}
		_, err = telegram.Render(telegram.PinSchedule{
			PeriodStart: time.Now(), MyGamesURL: cfg.MiniAppURL() + "?startapp=north",
		}, telegram.PinFormat(cfg.PinFormat))
		if err != nil {
			t.Fatalf("render pin for %q: %v", username, err)
		}
	}
}

func TestApplication(t *testing.T) {
	ctx := t.Context()
	pool, err := storage.Open(ctx, testutil.Postgres(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)

	var count int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM pg_tables WHERE schemaname = 'public'").Scan(&count); err != nil || count != 0 {
		t.Fatalf("expected empty schema, tables=%d err=%v", count, err)
	}
	if err := storage.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	const insert = `
		WITH u AS (
			INSERT INTO app_user (telegram_user_id, name) VALUES (5000000000, 'Alex') RETURNING id
		), g AS (
			INSERT INTO team (chat_id, public_key, name) VALUES (-1000000000001, 'demo', 'Demo') RETURNING id
		)
		INSERT INTO team_member (team_id, user_id, display_name, verified_at)
		SELECT g.id, u.id, 'Alex', now() FROM g, u`
	if _, err := pool.Exec(ctx, insert); err != nil {
		t.Fatal(err)
	}
	if err := storage.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM team_member").Scan(&count); err != nil || count != 1 {
		t.Fatalf("lost membership after second migration: count=%d err=%v", count, err)
	}
	const applied = "SELECT count(*) FROM goose_db_version WHERE version_id = 1 AND is_applied"
	if err := pool.QueryRow(ctx, applied).Scan(&count); err != nil || count != 1 {
		t.Fatalf("migration 1 applied %d times, err=%v", count, err)
	}

	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	srv := httptest.NewServer(app.New(pool, config.Config{}, func() time.Time { return now }))
	t.Cleanup(srv.Close)
	check := func(want int, body string) {
		t.Helper()
		resp, err := srv.Client().Get(srv.URL + "/healthz")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != want || string(data) != body || resp.Header.Get("Date") != now.Format(http.TimeFormat) {
			t.Fatalf("healthz: status=%d body=%q date=%q err=%v", resp.StatusCode, data, resp.Header.Get("Date"), err)
		}
	}
	check(http.StatusOK, "ok\n")
	pool.Close()
	check(http.StatusServiceUnavailable, "unavailable\n")
}
