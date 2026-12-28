package delivery

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/LedLimon/quizzy/backend/internal/storage"
	"github.com/LedLimon/quizzy/backend/internal/testutil"
	"github.com/LedLimon/quizzy/backend/migrations"
)

func TestJobWorker(t *testing.T) {
	ctx := t.Context()
	pool, err := storage.Open(ctx, testutil.Postgres(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)

	// Upgrade an existing installation. TestApplication covers a fresh DB.
	db := stdlib.OpenDBFromPool(pool)
	defer db.Close()
	provider, err := goose.NewProvider(goose.DialectPostgres, db, migrations.Files)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(ctx, 1); err != nil {
		t.Fatal(err)
	}
	newTeam := func(chat int64, key string) string {
		var id string
		if err := pool.QueryRow(ctx, `INSERT INTO team (chat_id, public_key, name)
			VALUES ($1, $2, $2) RETURNING id`, chat, key).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	a, b := newTeam(-1, "north"), newTeam(-2, "bridges")
	if err := storage.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}

	run := func(name string, test func(*testing.T, fixture)) {
		t.Run(name, func(t *testing.T) {
			if _, err := pool.Exec(t.Context(), "TRUNCATE delivery_job, delivery_attempt"); err != nil {
				t.Fatal(err)
			}
			test(t, fixture{pool, a, b})
		})
	}
	run("transaction and deduplication", testTransaction)
	run("two workers one job", testConcurrentClaim)
	run("busy team does not block another", testIndependentTeams)
	run("expired leases and stale workers", testRecovery)
	run("retries and permanent failures", testRetries)
	run("unknown requires review", testReview)
	run("interruption before and after send", testInterruption)
	run("recheck team after prepare", testSendBoundary)
	run("unknown pin only blocks pin creation", testPinRecovery)
	run("chat changed during send", testPinChatChange)
	run("review after migration", testPinReviewChat)
	run("rate limit across revisions", testPinRateLimit)
	run("pending migration before claim or send", testPendingMigration)
	run("correct a rejected pin number", testCorrectPinNumber)
}

func TestUpgradeUnboundPin(t *testing.T) {
	ctx := t.Context()
	pool, err := storage.Open(ctx, testutil.Postgres(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	db := stdlib.OpenDBFromPool(pool)
	defer db.Close()
	provider, err := goose.NewProvider(goose.DialectPostgres, db, migrations.Files)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(ctx, 17); err != nil {
		t.Fatal(err)
	}
	testutil.TwoTeams(t, pool)
	f := fixture{pool, testutil.North, testutil.Bridges}
	f.exec(t, `UPDATE team SET migrated_from_chat_id=-42 WHERE public_key='north';
		INSERT INTO delivery_job(team_id, kind, dedupe_key, status, message_id, last_error, attempts)
		SELECT id, 'REFRESH_PIN', 'legacy', 'SENT', 85, NULL, 1 FROM team WHERE public_key='north';
		INSERT INTO delivery_job(team_id, kind, dedupe_key, status, last_error, attempts)
		SELECT id, 'REFRESH_PIN', 'unknown', 'UNKNOWN', 'timeout', 1 FROM team WHERE public_key='bridges';
		INSERT INTO delivery_job(team_id, kind, dedupe_key, status, last_error, attempts)
		SELECT id, 'PROMOTED', k, 'UNKNOWN', 'timeout', 1 FROM team
		CROSS JOIN (VALUES ('found'), ('absent')) keys(k) WHERE public_key='north'`)
	if err := storage.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	f.revision(t, 1)
	step(t, Worker{Pool: pool, Prepare: func(_ context.Context, job Job) (Request, error) {
		t.Fatalf("editing or creating before checking an unbound legacy pin: %+v", job)
		return Request{}, nil
	}}, true)
	f.check(t, "pin:1", "UNKNOWN", 1)
	f.a = testutil.Bridges
	s := f.check(t, "unknown", "UNKNOWN", 1)
	p := f.pin(t)
	if p.Review == nil || p.Review.JobID == s.id {
		t.Fatalf("unbound legacy form reusable: %+v", p)
	}
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		return (Review{TeamID: f.a, JobID: p.Review.JobID, Attempt: 1}).Confirm(ctx, tx, 28)
	}); err != nil {
		t.Fatal(err)
	}
	f.revision(t, 2)
	step(t, f.worker(true, func(_ context.Context, j Job) (int64, error) {
		if j.PinMessageID != 28 || j.DedupeKey != "pin:2" {
			t.Fatalf("wrong destination after review: %+v", j)
		}
		return 28, nil
	}), true)
	step(t, Worker{Pool: pool}, false)
	for _, k := range []string{"found", "absent"} {
		job := f.check(t, k, "UNKNOWN", 1)
		r := Review{TeamID: testutil.North, JobID: job.id, Attempt: 1}
		resolve := func(tx pgx.Tx) error {
			if k == "found" {
				return r.Confirm(ctx, tx, 33)
			}
			return r.Retry(ctx, tx)
		}
		// The legacy team moved from -42. The old attempt has no chat
		// binding, so a decision without a fresh destination is ambiguous.
		for _, chat := range []int64{0, -42} {
			r.CheckedChatID = chat
			if err := pgx.BeginFunc(ctx, pool, resolve); !errors.Is(err, ErrStaleReview) {
				t.Fatalf("accepted legacy decision for chat %d: %v", chat, err)
			}
		}
		r.CheckedChatID = -1000000000001
		if err := pgx.BeginFunc(ctx, pool, resolve); err != nil {
			t.Fatal(err)
		}
	}
	f.check(t, "found", "SENT", 1)
	f.check(t, "absent", "PENDING", 1)
}

type fixture struct {
	pool *pgxpool.Pool
	a, b string
}

func (f fixture) enqueue(t *testing.T, jobs ...Job) {
	t.Helper()
	ctx := t.Context()
	err := pgx.BeginFunc(ctx, f.pool, func(tx pgx.Tx) error {
		for _, job := range jobs {
			if err := (Queue{}).Enqueue(ctx, tx, job); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func (f fixture) worker(edit bool, send func(context.Context, Job) (int64, error)) Worker {
	return Worker{Pool: f.pool, Prepare: func(_ context.Context, job Job) (Request, error) {
		return Request{Edit: edit, Send: func(ctx context.Context) (int64, error) {
			return send(ctx, job)
		}}, nil
	}}
}

func step(t *testing.T, w Worker, want bool) {
	t.Helper()
	if got, err := w.RunOnce(t.Context()); err != nil || got != want {
		t.Fatalf("RunOnce = %v, %v; want %v, nil", got, err, want)
	}
}

type state struct {
	id, reason string
	messageID  int64
	delay      float64
}

func (f fixture) check(t *testing.T, key, status string, attempt int) state {
	t.Helper()
	var s state
	var got string
	var n int
	err := f.pool.QueryRow(t.Context(), `
		SELECT id, status, attempts, coalesce(last_error, ''), coalesce(message_id, 0),
		       extract(epoch FROM run_at - updated_at)::float8
		FROM delivery_job WHERE dedupe_key = $1`, key).Scan(&s.id, &got, &n, &s.reason, &s.messageID, &s.delay)
	if err != nil || got != status || n != attempt {
		t.Fatalf("%s: got %s attempt %d (%v), want %s attempt %d", key, got, n, err, status, attempt)
	}
	return s
}

func testTransaction(t *testing.T, f fixture) {
	ctx := t.Context()
	createGame := func(teamID string) string {
		var id string
		err := f.pool.QueryRow(ctx, `
			INSERT INTO game(team_id, title, starts_at, time_zone, details, min_to_book,
				capacity, waitlist_enabled, reminders)
			VALUES ($1, 'Тест игры', now() + interval '1 day', 'UTC', '{}', 1, 4, true, '{}')
			RETURNING id`, teamID).Scan(&id)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	game, otherGame := createGame(f.a), createGame(f.b)
	job := Job{TeamID: f.a, GameID: &game, Kind: "REFRESH_PIN", DedupeKey: "pin:1", Payload: []byte(`{"revision":1}`)}
	var queue Enqueuer = Queue{}
	calls := 0
	w := f.worker(true, func(ctx context.Context, got Job) (int64, error) {
		calls++
		var revision int
		err := f.pool.QueryRow(ctx, "SELECT schedule_revision FROM team WHERE id=$1", got.TeamID).Scan(&revision)
		if err != nil || revision != 1 || got.GameID == nil || *got.GameID != game || len(got.Payload) == 0 {
			t.Fatalf("job=%+v revision=%d err=%v", got, revision, err)
		}
		return 42, nil
	})
	change := func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "UPDATE team SET schedule_revision = schedule_revision + 1 WHERE id=$1", f.a); err != nil {
			return err
		}
		if err := queue.Enqueue(ctx, tx, job); err != nil {
			return err
		}
		step(t, w, false) // another connection cannot see the uncommitted job
		return nil
	}
	rollback := errors.New("abort business change")
	err := pgx.BeginFunc(ctx, f.pool, func(tx pgx.Tx) error {
		if err := change(tx); err != nil {
			return err
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatal(err)
	}
	var revision, count int
	err = f.pool.QueryRow(ctx, `SELECT schedule_revision, (SELECT count(*) FROM delivery_job)
		FROM team WHERE id=$1`, f.a).Scan(&revision, &count)
	if err != nil || revision != 0 || count != 0 {
		t.Fatalf("rollback: revision=%d jobs=%d err=%v", revision, count, err)
	}
	if err := pgx.BeginFunc(ctx, f.pool, change); err != nil {
		t.Fatal(err)
	}
	f.enqueue(t, job)
	step(t, w, true)
	f.enqueue(t, job)
	step(t, w, false)
	if s := f.check(t, job.DedupeKey, "SENT", 1); calls != 1 || s.messageID != 42 {
		t.Fatalf("calls=%d state=%+v", calls, s)
	}
	job.TeamID, job.GameID = f.b, &otherGame
	if err := pgx.BeginFunc(ctx, f.pool, func(tx pgx.Tx) error {
		return queue.Enqueue(ctx, tx, job)
	}); err == nil {
		t.Fatal("accepted a conflicting key from another team")
	}
}

func testConcurrentClaim(t *testing.T, f fixture) {
	f.enqueue(t, Job{TeamID: f.a, Kind: "NOTICE", DedupeKey: "once"})
	var calls atomic.Int32
	w := f.worker(false, func(context.Context, Job) (int64, error) {
		calls.Add(1)
		return 1, nil
	})
	start := make(chan struct{})
	done := make(chan error, 2)
	for range 2 {
		go func() {
			<-start
			_, err := w.RunOnce(t.Context())
			done <- err
		}()
	}
	close(start)
	for range 2 {
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("sent %d times", calls.Load())
	}
	f.check(t, "once", "SENT", 1)
}

func testIndependentTeams(t *testing.T, f fixture) {
	f.enqueue(t, Job{TeamID: f.a, Kind: "NOTICE", DedupeKey: "slow"})
	started, release := make(chan struct{}), make(chan struct{})
	slow := f.worker(false, func(ctx context.Context, job Job) (int64, error) {
		close(started)
		select {
		case <-release:
			return 1, nil
		case <-ctx.Done():
			return 0, ctx.Err()
		}
	})
	done := make(chan error, 1)
	go func() {
		_, err := slow.RunOnce(t.Context())
		done <- err
	}()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("worker stopped before send: %v", err)
	}
	defer func() {
		close(release)
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	f.check(t, "slow", "SENDING", 1)
	f.enqueue(t, Job{TeamID: f.a, Kind: "NOTICE", DedupeKey: "same"})
	f.enqueue(t, Job{TeamID: f.b, Kind: "NOTICE", DedupeKey: "other"})
	fast := f.worker(false, func(ctx context.Context, job Job) (int64, error) {
		if job.TeamID != f.b {
			t.Fatalf("concurrent send for busy team: %+v", job)
		}
		return 2, nil
	})
	step(t, fast, true)
	step(t, fast, false)
	f.check(t, "other", "SENT", 1)
	f.check(t, "same", "PENDING", 0)
}

func testRecovery(t *testing.T, f fixture) {
	ctx := t.Context()
	crashed := Worker{Pool: f.pool}
	expire := func(id string) {
		t.Helper()
		if _, err := f.pool.Exec(ctx, "UPDATE delivery_job SET lease_until=now() WHERE id=$1", id); err != nil {
			t.Fatal(err)
		}
	}
	job := Job{TeamID: f.a, Kind: "REFRESH_PIN", DedupeKey: "pin"}
	f.enqueue(t, job)
	first, err := crashed.claim(ctx) // crashed before starting a request
	if err != nil {
		t.Fatal(err)
	}
	expire(first.id)
	if err := crashed.recoverExpired(ctx); err != nil {
		t.Fatal(err)
	}
	edit, err := crashed.claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := crashed.start(ctx, first, false); !errors.Is(err, errLeaseLost) {
		t.Fatalf("stale worker started a request: %v", err)
	}
	if err := crashed.start(ctx, edit, true); err != nil {
		t.Fatal(err)
	}
	expire(edit.id)
	restarted := f.worker(true, func(ctx context.Context, job Job) (int64, error) {
		err := crashed.finish(ctx, edit, outcome{status: "SENT", messageID: 10})
		if !errors.Is(err, errLeaseLost) {
			t.Fatalf("stale result: %v", err)
		}
		return 20, nil
	})
	step(t, restarted, true)
	if s := f.check(t, "pin", "SENT", 3); s.messageID != 20 {
		t.Fatalf("lost edit: %+v", s)
	}

	f.enqueue(t, Job{TeamID: f.a, Kind: "NOTICE", DedupeKey: "send"})
	// Telegram accepted the post but the worker lost its lease before saving
	// the result. A new process has no way to distinguish this from a timeout.
	late := f.worker(false, func(ctx context.Context, job Job) (int64, error) {
		s := f.check(t, "send", "SENDING", 1)
		expire(s.id)
		return 30, nil
	})
	if _, err := late.RunOnce(ctx); !errors.Is(err, errLeaseLost) {
		t.Fatalf("late worker: %v", err)
	}
	step(t, restarted, false)
	s := f.check(t, "send", "UNKNOWN", 1)
	if s.reason != "send lease expired" {
		t.Fatalf("missing crash reason: %+v", s)
	}
	review := Review{TeamID: f.a, JobID: s.id, Attempt: 1}
	if err := pgx.BeginFunc(ctx, f.pool, func(tx pgx.Tx) error {
		return review.Confirm(ctx, tx, 30)
	}); err != nil {
		t.Fatal(err)
	}
	step(t, restarted, false)
	if s := f.check(t, "send", "SENT", 1); s.messageID != 30 {
		t.Fatalf("lost confirmed ID: %+v", s)
	}
}

func (f fixture) makeDue(t *testing.T, key string) {
	t.Helper()
	if _, err := f.pool.Exec(t.Context(), "UPDATE delivery_job SET run_at=now() WHERE dedupe_key=$1", key); err != nil {
		t.Fatal(err)
	}
}

func testRetries(t *testing.T, f fixture) {
	job := Job{TeamID: f.a, Kind: "REFRESH_PIN", DedupeKey: "edit", RunAt: time.Now().Add(time.Hour)}
	f.enqueue(t, job)
	timeout := f.worker(true, func(context.Context, Job) (int64, error) {
		return 0, context.DeadlineExceeded
	})
	step(t, timeout, false)
	for i := 1; i <= 2; i++ {
		f.makeDue(t, "edit")
		step(t, timeout, true)
		s := f.check(t, "edit", "PENDING", i)
		if s.delay < float64(i) || s.delay > float64(i)*1.5 {
			t.Fatalf("unexpected backoff: %+v", s)
		}
	}
	f.makeDue(t, "edit")
	step(t, f.worker(true, func(context.Context, Job) (int64, error) { return 3, nil }), true)
	f.check(t, "edit", "SENT", 3)

	f.enqueue(t, Job{TeamID: f.a, Kind: "NOTICE", DedupeKey: "limited"})
	reject := func(err error) Worker {
		return f.worker(false, func(context.Context, Job) (int64, error) { return 0, err })
	}
	limited := reject(fmt.Errorf("429: %w", &RateLimit{RetryAfter: 93 * time.Second}))
	step(t, limited, true)
	step(t, limited, false)
	if s := f.check(t, "limited", "PENDING", 1); s.delay != 93 {
		t.Fatalf("ignored retry_after: %+v", s)
	}
	f.makeDue(t, "limited")
	step(t, reject(ErrNotSent), false)
	f.exec(t, "UPDATE delivery_attempt SET retry_at=now() WHERE retry_at IS NOT NULL")
	step(t, reject(ErrNotSent), true)
	f.check(t, "limited", "PENDING", 2)
	f.makeDue(t, "limited")
	step(t, reject(ErrAccessDenied), true)
	step(t, limited, false)
	if s := f.check(t, "limited", "FAILED", 3); s.reason != ErrAccessDenied.Error() {
		t.Fatalf("missing access error: %+v", s)
	}
}

func testReview(t *testing.T, f fixture) {
	ctx := t.Context()
	job := Job{TeamID: f.a, Kind: "NOTICE", DedupeKey: "notice"}
	f.enqueue(t, job)
	calls := 0
	w := f.worker(false, func(context.Context, Job) (int64, error) {
		calls++
		switch calls {
		case 1:
			return 0, fmt.Errorf("sensitive URL: %w", context.DeadlineExceeded)
		case 2:
			return 0, errors.New("unexpected EOF")
		}
		return 9, nil
	})
	step(t, w, true)
	f.enqueue(t, job)
	step(t, w, false)
	s := f.check(t, "notice", "UNKNOWN", 1)
	if s.reason != "send timed out" || calls != 1 {
		t.Fatalf("calls=%d state=%+v", calls, s)
	}
	retry := func(team string, attempt int) error {
		return pgx.BeginFunc(ctx, f.pool, func(tx pgx.Tx) error {
			return (Review{TeamID: team, JobID: s.id, Attempt: attempt}).Retry(ctx, tx)
		})
	}
	if retry(f.b, 1) == nil {
		t.Fatal("accepted review from another team")
	}
	if err := retry(f.a, 1); err != nil {
		t.Fatal(err)
	}
	step(t, w, true)
	f.check(t, "notice", "UNKNOWN", 2)
	if retry(f.a, 1) == nil {
		t.Fatal("accepted stale review")
	}
	step(t, w, false)
	if err := retry(f.a, 2); err != nil {
		t.Fatal(err)
	}
	step(t, w, true)
	f.check(t, "notice", "SENT", 3)

	// A notification sent to a known previous chat must be rechecked at
	// the current destination, even when the job and attempt match.
	f.exec(t, `WITH j AS (
		INSERT INTO delivery_job(team_id, kind, dedupe_key, status, last_error, attempts)
		VALUES ($1,'PROMOTED','moved','UNKNOWN','timeout',1) RETURNING id
	)
	INSERT INTO delivery_attempt(job_id,attempt,chat_id) SELECT id,1,-807 FROM j`, f.a)
	moved := f.check(t, "moved", "UNKNOWN", 1)
	review := Review{TeamID: f.a, JobID: moved.id, Attempt: 1}
	confirm := func(tx pgx.Tx) error { return review.Confirm(ctx, tx, 92) }
	if err := pgx.BeginFunc(ctx, f.pool, confirm); !errors.Is(err, ErrStaleReview) {
		t.Fatalf("accepted old destination: %v", err)
	}
	if err := f.pool.QueryRow(ctx, "SELECT chat_id FROM team WHERE id=$1", f.a).Scan(&review.CheckedChatID); err != nil {
		t.Fatal(err)
	}
	if err := pgx.BeginFunc(ctx, f.pool, confirm); err != nil {
		t.Fatal(err)
	}
	f.check(t, "moved", "SENT", 1)
}

func testInterruption(t *testing.T, f fixture) {
	f.enqueue(t, Job{TeamID: f.a, Kind: "NOTICE", DedupeKey: "interrupt"})
	step(t, Worker{Pool: f.pool, Prepare: func(context.Context, Job) (Request, error) {
		return Request{}, context.DeadlineExceeded
	}}, true)
	f.check(t, "interrupt", "PENDING", 1)
	f.makeDue(t, "interrupt")

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	w := f.worker(false, func(ctx context.Context, job Job) (int64, error) {
		cancel()
		return 0, ctx.Err()
	})
	if _, err := w.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if s := f.check(t, "interrupt", "UNKNOWN", 2); s.reason != "send interrupted" {
		t.Fatalf("lost uncertainty on shutdown: %+v", s)
	}

	f.enqueue(t, Job{TeamID: f.a, Kind: "NOTICE", DedupeKey: "empty"})
	step(t, f.worker(false, func(context.Context, Job) (int64, error) { return 0, nil }), true)
	f.check(t, "empty", "UNKNOWN", 1)
}
