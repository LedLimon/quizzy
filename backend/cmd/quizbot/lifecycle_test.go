package main

import (
	"context"
	"testing"
	"time"

	"github.com/LedLimon/quizzy/backend/internal/storage"
	"github.com/LedLimon/quizzy/backend/internal/testutil"
)

func TestServeGameLifecycleWithoutTelegram(t *testing.T) {
	dsn := testutil.Postgres(t)
	t.Setenv("APP_ENV", "test")
	t.Setenv("DATABASE_URL", dsn)
	t.Setenv("EXTERNAL_DELIVERY_ENABLED", "false")
	t.Setenv("TELEGRAM_BOT_TOKEN", "")
	t.Setenv("HTTP_ADDR", "127.0.0.1:0")
	ctx := t.Context()
	if err := run(ctx, []string{"migrate"}); err != nil {
		t.Fatal(err)
	}
	pool, err := storage.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	testutil.TwoTeams(t, pool)
	_, err = pool.Exec(ctx, `INSERT INTO game(team_id, title, starts_at, time_zone, details,
		min_to_book, capacity, waitlist_enabled, reminders, status)
		VALUES ($1,'Квиз',now()-interval '4 hours','Europe/Moscow','{}',1,1,true,'{}','PUBLISHED')`, testutil.North)
	if err != nil {
		t.Fatal(err)
	}

	server, stop := context.WithTimeout(ctx, 15*time.Second)
	defer stop()
	done := make(chan error, 1)
	go func() { done <- run(server, []string{"serve"}) }()
	for {
		select {
		case err := <-done:
			t.Fatalf("server exited before catch-up: %v", err)
		case <-server.Done():
			t.Fatal("missed game was never archived")
		case <-time.After(25 * time.Millisecond):
		}
		var processed bool
		err := pool.QueryRow(ctx, `SELECT status='FINISHED' AND roster_frozen_at=starts_at
			AND archived_at=starts_at + interval '3 hours' AND EXISTS (
				SELECT FROM delivery_job WHERE kind='REFRESH_PIN' AND status='PENDING' AND attempts=0)
			FROM game`).Scan(&processed)
		if err != nil {
			t.Fatal(err)
		}
		if processed {
			break
		}
	}
	stop()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
