package main

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LedLimon/quizzy/backend/internal/catalog"
	"github.com/LedLimon/quizzy/backend/internal/storage"
	"github.com/LedLimon/quizzy/backend/internal/testutil"
)

type serveProvider struct {
	code    string
	now     func() time.Time
	blocked chan struct{}
}

func (p serveProvider) Code() string { return p.code }

func (p serveProvider) Fetch(ctx context.Context, city catalog.City, from, to time.Time) (catalog.ImportBatch, error) {
	if p.blocked != nil {
		select {
		case <-ctx.Done():
			return catalog.ImportBatch{}, ctx.Err()
		case <-p.blocked:
			return catalog.ImportBatch{}, catalog.ErrSchedule
		}
	}
	b, err := catalog.NewBatch(p.code, city, from, to)
	if err != nil {
		return b, err
	}
	b.AddEvent(catalog.ExternalQuizEvent{Title: "Квиз", ExternalKey: "42", StartsAt: from.AddDate(0, 0, 1)},
		catalog.Source{URL: "https://stub.invalid/", ReadAt: p.now()})
	return b, nil
}

func TestCatalogSyncServe(t *testing.T) {
	dsn := testutil.Postgres(t)
	t.Setenv("APP_ENV", "test")
	t.Setenv("DATABASE_URL", dsn)
	t.Setenv("EXTERNAL_DELIVERY_ENABLED", "false")
	t.Setenv("TELEGRAM_BOT_TOKEN", "")
	t.Setenv("HTTP_ADDR", "127.0.0.1:0")
	t.Setenv("IMPORT_INTERVAL", "1s")
	t.Setenv("IMPORT_HORIZON_DAYS", "14")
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
	var tick atomic.Int64
	now := func() time.Time { return time.Date(2027, 1, 1, 0, 0, int(tick.Load()), 0, time.UTC) }
	city := catalog.City{Name: "Санкт-Петербург", TimeZone: "Europe/Moscow"}
	blocked := make(chan struct{})
	server, stop := context.WithTimeout(ctx, 15*time.Second)
	defer stop()
	done := make(chan error, 1)
	go func() {
		done <- runWithCatalog(server, []string{"serve"}, now,
			catalog.Feed{Provider: serveProvider{"slow", now, blocked}, City: city, MinInterval: time.Hour},
			catalog.Feed{Provider: serveProvider{"ready", now, nil}, City: city})
	}()
	wait := func(query string) {
		t.Helper()
		for {
			select {
			case err := <-done:
				t.Fatalf("serve exited: %v", err)
			case <-server.Done():
				t.Fatalf("timeout: %s", query)
			case <-time.After(25 * time.Millisecond):
			}
			var ok bool
			if err := pool.QueryRow(ctx, query).Scan(&ok); err != nil {
				t.Fatal(err)
			}
			if ok {
				return
			}
		}
	}
	wait(`SELECT count(*)=2 AND bool_or(provider='ready' AND status='OK')
        AND bool_or(provider='slow' AND status='RUNNING') FROM import_run`)
	close(blocked)
	tick.Store(1)
	wait(`SELECT count(*)=3 AND count(*) FILTER(WHERE status='OK')=2
        AND bool_or(provider='slow' AND status='FAILED') FROM import_run`)
	stop()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	var ok bool
	if err := pool.QueryRow(ctx, `SELECT count(*)=1 AND max(version)=1 FROM catalog_event`).Scan(&ok); err != nil || !ok {
		t.Fatalf("duplicate event: %v", err)
	}
}
