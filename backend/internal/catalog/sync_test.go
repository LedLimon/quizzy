package catalog

import (
	"context"
	"errors"
	"net/http"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/LedLimon/quizzy/backend/internal/storage"
	"github.com/LedLimon/quizzy/backend/internal/testutil"
)

type synthetic struct {
	code  string
	fetch func(context.Context, City, time.Time, time.Time) (ImportBatch, error)
}

func (p synthetic) Code() string { return p.code }
func (p synthetic) Fetch(ctx context.Context, c City, from, to time.Time) (ImportBatch, error) {
	return p.fetch(ctx, c, from, to)
}

var spb = City{"Санкт-Петербург", "Europe/Moscow"}

func syncDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	db, err := storage.Open(t.Context(), testutil.Postgres(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	if err := storage.Migrate(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	return db
}

func checkDB(t *testing.T, db *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	var ok bool
	if err := db.QueryRow(t.Context(), sql, args...).Scan(&ok); err != nil || !ok {
		t.Fatalf("expected true: %s (%v): %v", sql, args, err)
	}
}

func TestCatalogSync(t *testing.T) {
	ctx := t.Context()
	db := syncDB(t)
	testutil.TwoTeams(t, db)
	client := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		body, err := os.ReadFile("testdata" + r.URL.Path + ".json")
		if err != nil {
			t.Error(err)
			w.WriteHeader(500)
			return
		}
		_, _ = w.Write(body)
	}))
	now := time.Date(2026, 12, 30, 6, 0, 0, 0, time.UTC)
	s := Syncer{db, func() time.Time { return now }, 3 * time.Hour, 14}
	var path string
	var cancelled bool
	var age time.Duration
	feed := Feed{City: spb, Direct: true, Provider: synthetic{"fixture", func(ctx context.Context, c City, from, to time.Time) (ImportBatch, error) {
		b, err := (fixtureProvider{client, path}).Fetch(ctx, c, from, to)
		if err != nil {
			return b, err
		}
		// Same adapter and HTTPS transport, controlled observation clock.
		b.ReadAt = now.Add(-age)
		b.Sources[0].ReadAt = b.ReadAt
		for i := range b.Events {
			b.Events[i].Sources[0].ReadAt = b.ReadAt
			b.Events[i].Cancelled = cancelled
		}
		return b, nil
	}}}
	run := func(name string) {
		t.Helper()
		path = "/" + name
		if err := s.RunDue(ctx, feed); err != nil {
			t.Fatal(err)
		}
		now = now.Add(s.Interval)
	}

	run("window")
	checkDB(t, db, `SELECT status='OK' AND found=4 AND changed=4 AND from_inclusive='2026-12-30 00:00+03'
        AND to_exclusive='2027-01-13 00:00+03' FROM import_run`)
	var id string
	if err := db.QueryRow(ctx, `SELECT catalog_event_id FROM source_event WHERE external_key='42'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	insert := `INSERT INTO game(team_id,catalog_event_id,title,starts_at,time_zone,details,min_to_book,capacity,waitlist_enabled,reminders,status)
        VALUES ($1,$2,'Свой квиз','2026-12-31 00:00+03','Europe/Moscow','{"venue":"Вручную"}',1,$3,true,'{}',$4)`
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(insert, testutil.North, id, 4, "PUBLISHED")
	exec(insert, testutil.Bridges, id, 8, "DRAFT")
	reject := func(event, code string) {
		t.Helper()
		_, err := db.Exec(ctx, insert, testutil.North, event, 2, "DRAFT")
		var pg *pgconn.PgError
		if !errors.As(err, &pg) || pg.Code != code {
			t.Fatalf("expected %s, got %v", code, err)
		}
	}
	reject(id, "23505")
	reject("00000000-0000-4000-8000-000000000033", "23503")
	exec(`INSERT INTO registration(team_id,game_id,member_id,added_by,status,queue_seq)
        SELECT g.team_id,g.id,m.id,m.id,'MAIN',1 FROM game g JOIN team_member m ON g.team_id=m.team_id
        WHERE g.status='PUBLISHED' AND m.user_id=$1`, testutil.Dima)

	run("window")
	run("window")
	checkDB(t, db, `SELECT count(*)=4 AND max(version)=1 FROM catalog_event`)
	checkDB(t, db, `SELECT count(*)=4 FROM source_event_version`)
	checkDB(t, db, `SELECT count(*)=2 FROM import_run WHERE changed=0`)
	run("moved")
	run("moved")
	checkDB(t, db, `SELECT version=2 AND status='ACTIVE' AND starts_at='2027-01-01 19:30+03'
        AND data->>'Venue'='Второй зал' FROM catalog_event WHERE id=$1`, id)
	checkDB(t, db, `SELECT count(*)=2 AND count(DISTINCT fingerprint)=2 AND
        bool_or(data->>'Venue'='Первый зал' AND sources->0->>'URL'='https://example.com/window')
        FROM source_event_version WHERE external_key='42'`)
	checkDB(t, db, `SELECT missing AND status='CHECK_REQUIRED' FROM catalog_event WHERE data->>'ExternalKey'='free'`)
	checkDB(t, db, `SELECT count(*)=2 AND bool_and(starts_at='2026-12-31 00:00+03' AND version=1 AND
        details->>'venue'='Вручную' AND capacity=CASE WHEN team_id=$1 THEN 4 ELSE 8 END) FROM game`, testutil.North)

	exec(`UPDATE game SET status='CANCELLED',cancellation_reason='Решение капитана',archived_at=now(),
        roster_frozen_at=now(),roster_snapshot='{"saved":true}' WHERE status='PUBLISHED'`)
	exec(insert, testutil.North, id, 3, "DRAFT")
	path = "/changed"
	if err := s.RunDue(ctx, feed); !errors.Is(err, ErrSchedule) {
		t.Fatal(err)
	}
	checkDB(t, db, `SELECT status='CHECK_REQUIRED' AND NOT missing AND NOT stale FROM catalog_event WHERE id=$1`, id)
	checkDB(t, db, `SELECT review_reason='SCHEDULE' AND version=2 FROM source_event WHERE external_key='42'`)
	now = now.Add(s.Interval)
	run("empty")
	checkDB(t, db, `SELECT status='CHECK_REQUIRED' AND stale AND NOT missing FROM catalog_event WHERE id=$1`, id)
	age = 24 * time.Hour
	run("window")
	checkDB(t, db, `SELECT version=2 AND data->>'Venue'='Второй зал' FROM source_event WHERE external_key='42'`)
	age = 0
	run("window")
	run("partial")
	checkDB(t, db, `SELECT missing_since IS NULL FROM source_event WHERE external_key='free'`)
	cancelled = true
	run("moved")
	checkDB(t, db, `SELECT status='CANCELLED' AND NOT missing AND NOT stale FROM catalog_event WHERE id=$1`, id)
	checkDB(t, db, `SELECT count(DISTINCT status)=4 AND min(problems)>0 FROM import_run WHERE status<>'OK'`)
	checkDB(t, db, `SELECT count(*)=1 AND bool_and(g.cancellation_reason='Решение капитана'
        AND g.roster_snapshot='{"saved":true}' AND r.status='MAIN' AND g.capacity=4)
        FROM game g JOIN registration r ON g.id=r.game_id WHERE g.status='CANCELLED'`)
	checkDB(t, db, `SELECT count(*)=2 FROM game WHERE status='DRAFT'`)
}

func TestCatalogReviewBySource(t *testing.T) {
	ctx := t.Context()
	db := syncDB(t)
	testutil.TwoTeams(t, db)
	now := time.Date(2032, 1, 5, 0, 0, 0, 0, time.UTC)
	s := Syncer{db, func() time.Time { return now }, time.Hour, 14}
	game := ExternalQuizEvent{ExternalKey: "1", Title: "Игра", Organizer: "Клуб", League: "А", Number: "1",
		Venue: "Зал", StartsAt: now.Add(48 * time.Hour), Price: Price{Unit: "PER_PERSON", AmountKopecks: new(int64(50000))}}
	run := func(code string, broken bool, events ...ExternalQuizEvent) {
		t.Helper()
		p := synthetic{code, func(_ context.Context, city City, from, to time.Time) (ImportBatch, error) {
			if broken {
				return ImportBatch{}, ErrSchedule
			}
			b, err := NewBatch(code, city, from, to)
			src := Source{"https://example.org/" + code, now}
			b.RecordSource(src)
			for _, e := range events {
				b.AddEvent(e, src)
			}
			return b, err
		}}
		err := s.RunDue(ctx, Feed{City: spb, Provider: p, Direct: code == "club"})
		if broken && !errors.Is(err, ErrSchedule) || !broken && err != nil {
			t.Fatalf("%s: %v", code, err)
		}
	}
	check := func(status string, warnings ...string) {
		t.Helper()
		tx, err := db.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		to := game.StartsAt.Add(time.Hour)
		list, err := List(ctx, tx, testutil.North, Filters{From: &now, To: &to, Provider: "board"}, now)
		if err != nil || len(list.Items) != 1 {
			t.Fatal(list, err)
		}
		item := list.Items[0]
		sel, err := Select(ctx, tx, testutil.North, item.ID, now)
		if err != nil || item.Status != status || sel.Status != status || !slices.Equal(item.Warnings, warnings) ||
			!slices.Equal(sel.Warnings, warnings) || item.Version != sel.Version {
			t.Fatalf("want %s %v, got %+v %+v %v", status, warnings, item, sel, err)
		}
	}
	bad := game
	bad.Price.AmountKopecks = new(int64(-1))
	run("board", false, bad)
	check("CHECK_REQUIRED", "Не удалось подтвердить цену игры.")
	run("club", false, game, ExternalQuizEvent{Title: "Нет времени"})
	check("ACTIVE")
	now = now.Add(s.Interval)
	run("board", true)
	check("ACTIVE")
	run("club", true)
	check("CHECK_REQUIRED", "Не удалось распознать афишу. Показаны сохранённые данные.")
	now = now.Add(s.Interval)
	run("club", false, game)
	run("board", false, game)
	check("ACTIVE")
	now = now.Add(s.Interval)
	run("club", false) // an explicit empty list supplies no evidence of absence
	check("ACTIVE")
	different := game
	different.Price.AmountKopecks = new(int64(70000))
	run("board", false, different)
	check("CHECK_REQUIRED", "Источники расходятся в условиях игры.")
	now = now.Add(s.Interval)
	run("board", false, game)
	check("CHECK_REQUIRED", "Данные устарели.")
	checkDB(t, db, `SELECT count(*)=1 AND bool_and(stale AND NOT missing AND NOT conflicting) FROM catalog_event`)
	run("club", false, game)
	check("ACTIVE")
	now = now.Add(2 * s.Interval) // age out between imports
	check("CHECK_REQUIRED", "Данные устарели.")
}

func TestCatalogSyncConcurrentSources(t *testing.T) {
	ctx := t.Context()
	db := syncDB(t)
	now := time.Date(2027, 3, 27, 19, 0, 0, 0, time.UTC)
	s := Syncer{db, func() time.Time { return now }, 3 * time.Hour, 14}
	city := City{"Berlin", "Europe/Berlin"}
	var calls atomic.Int32
	venue := "Hall"
	feed := func(code, league string, direct bool) Feed {
		return Feed{City: city, Direct: direct, MinInterval: 4 * time.Hour, Provider: synthetic{code, func(ctx context.Context, c City, from, to time.Time) (ImportBatch, error) {
			calls.Add(1)
			b, err := NewBatch(code, c, from, to)
			if err != nil {
				return b, err
			}
			e := ExternalQuizEvent{Organizer: "Quiz", League: league, Number: "1", Title: code, Venue: venue,
				StartsAt: from.AddDate(0, 0, 5), EventURL: "https://example.invalid/" + code}
			b.AddEvent(e, Source{URL: e.EventURL, ReadAt: now})
			return b, nil
		}}}
	}
	direct, other := feed("club", "A", true), feed("board", "a", false)
	var wg sync.WaitGroup
	for range 5 {
		for _, f := range []Feed{other, direct} {
			wg.Go(func() {
				if err := s.RunDue(ctx, f); err != nil {
					t.Error(err)
				}
			})
		}
	}
	wg.Wait()
	now = now.Add(3 * time.Hour)
	if err := s.RunDue(ctx, other); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 {
		t.Fatalf("%d fetches", calls.Load())
	}
	checkDB(t, db, `SELECT count(*)=2 AND bool_and(to_exclusive-from_inclusive=interval '335 hours')
        FROM import_run WHERE status='OK'`)
	checkDB(t, db, `SELECT count(*)=1 AND bool_and(data->>'Title'='club' AND status='ACTIVE') FROM catalog_event`)
	checkDB(t, db, `SELECT count(*)=2 AND count(DISTINCT catalog_event_id)=1 FROM source_event`)

	// Missing league isn't a positive match even if number, time and venue agree.
	if err := s.RunDue(ctx, feed("uncertain", "", false)); err != nil {
		t.Fatal(err)
	}
	checkDB(t, db, `SELECT count(*)=2 AND bool_and(status='CHECK_REQUIRED' AND cardinality(ambiguous_with)=1
        AND id<>ambiguous_with[1]) FROM catalog_event`)
	now = now.Add(time.Hour)
	venue = "New hall"
	if err := s.RunDue(ctx, direct); err != nil {
		t.Fatal(err)
	}
	checkDB(t, db, `SELECT conflicting AND data->>'Venue'='New hall' FROM catalog_event WHERE data->>'Title'='club'`)
	now = now.Add(3 * time.Hour)
	venue = "Hall"
	if err := s.RunDue(ctx, feed("uncertain", "B", false)); err != nil {
		t.Fatal(err)
	}
	checkDB(t, db, `SELECT conflicting AND status='CHECK_REQUIRED' AND cardinality(ambiguous_with)=0
		FROM catalog_event WHERE data->>'Title'='club'`)
}

func TestCatalogSyncLateWorker(t *testing.T) {
	db := syncDB(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	start := time.Date(2027, 1, 1, 9, 0, 0, 0, time.UTC)
	entered, release := make(chan struct{}), make(chan struct{})
	run := func(title string, at time.Time) error {
		s := Syncer{db, func() time.Time { return at }, 3 * time.Hour, 14}
		p := synthetic{"club", func(ctx context.Context, c City, from, to time.Time) (ImportBatch, error) {
			if title == "late" {
				close(entered)
				select {
				case <-ctx.Done():
					return ImportBatch{}, ctx.Err()
				case <-release:
				}
			}
			b, err := NewBatch("club", c, from, to)
			if err != nil {
				return b, err
			}
			src := Source{"https://example.invalid/list", at}
			e := ExternalQuizEvent{ExternalKey: "42", Title: title, StartsAt: from.AddDate(0, 0, 1)}
			b.AddEvent(e, src)
			if title == "conflict" {
				e.Cancelled = true
			}
			b.AddEvent(e, src)
			return b, nil
		}}
		return s.RunDue(ctx, Feed{Provider: p, City: spb})
	}
	done := make(chan error, 1)
	go func() { done <- run("late", start) }()
	select {
	case <-entered:
	case err := <-done:
		t.Fatalf("first worker: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := run("current", start.Add(3*time.Hour)); err != nil {
		t.Fatal(err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := run("conflict", start.Add(6*time.Hour)); err != nil {
		t.Fatal(err)
	}
	checkDB(t, db, `SELECT count(*)=3 AND bool_or(status='FAILED') AND bool_or(status='OK' AND found=1)
        AND bool_or(status='PARTIAL' AND problems=1) FROM import_run`)
	checkDB(t, db, `SELECT version=2 AND data->>'Title'='current' AND status='CHECK_REQUIRED' AND NOT missing FROM catalog_event`)
	checkDB(t, db, `SELECT version=1 AND review_reason='DETAILS' FROM source_event`)
}
