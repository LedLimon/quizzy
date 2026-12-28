package delivery

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func (f fixture) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := f.pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func (f fixture) revision(t *testing.T, revision int) {
	t.Helper()
	f.exec(t, "UPDATE team SET schedule_revision=$2 WHERE id=$1", f.a, revision)
	f.enqueue(t, Job{TeamID: f.a, Kind: "REFRESH_PIN", DedupeKey: fmt.Sprintf("pin:%d", revision),
		Payload: []byte(fmt.Sprintf(`{"revision":%d}`, revision))})
}

func (f fixture) pin(t *testing.T) Pin {
	t.Helper()
	var pin Pin
	err := pgx.BeginFunc(t.Context(), f.pool, func(tx pgx.Tx) error {
		var err error
		pin, _, err = ReadPin(t.Context(), tx, f.a)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return pin
}

func testCorrectPinNumber(t *testing.T, f fixture) {
	ctx := t.Context()
	f.revision(t, 12)
	step(t, f.worker(false, func(context.Context, Job) (int64, error) {
		return 0, context.DeadlineExceeded
	}), true)
	confirm := func(p *PinAttempt, id int64) error {
		t.Helper()
		if p == nil {
			t.Fatal("expected a fresh review")
		}
		return pgx.BeginFunc(ctx, f.pool, func(tx pgx.Tx) error {
			return (Review{TeamID: f.a, JobID: p.JobID, Attempt: p.Attempt}).Confirm(ctx, tx, id)
		})
	}
	first := f.pin(t).Review
	if err := confirm(first, 53); err != nil {
		t.Fatal(err)
	}
	step(t, Worker{Pool: f.pool, Prepare: func(_ context.Context, job Job) (Request, error) {
		if job.PinMessageID != 53 {
			t.Fatalf("unexpected target: %d", job.PinMessageID)
		}
		return Request{}, ErrPermanent
	}}, true)
	if err := confirm(first, 54); !errors.Is(err, ErrStaleReview) {
		t.Fatalf("old form accepted: %v", err)
	}
	if err := confirm(f.pin(t).Review, 54); err != nil {
		t.Fatal(err)
	}
	step(t, f.worker(true, func(_ context.Context, job Job) (int64, error) {
		if job.PinMessageID != 54 {
			t.Fatalf("correction lost: %d", job.PinMessageID)
		}
		return 0, ErrPermanent
	}), true)
	if err := confirm(f.pin(t).Review, 55); err != nil {
		t.Fatal(err)
	}
	step(t, f.worker(true, func(_ context.Context, job Job) (int64, error) {
		return job.PinMessageID, nil
	}), true)
	if s := f.check(t, "pin:12", "SENT", 4); s.messageID != 55 {
		t.Fatalf("wrong post pinned: %+v", s)
	}
}

func testPendingMigration(t *testing.T, f fixture) {
	f.revision(t, 11)
	l, err := (Worker{Pool: f.pool}).claim(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	f.exec(t, `INSERT INTO telegram_inbox(update_id,kind,payload,status,lease_until)
		VALUES (990,'migrate',jsonb_build_object('ChatID',$1::bigint,'NewChatID',-707),
			'PROCESSING',now()+interval '1 minute')`, l.ChatID)
	w := Worker{Pool: f.pool}
	if err := w.start(t.Context(), l, false); !errors.Is(err, errSkipped) {
		t.Fatalf("migration should stop the prepared delivery, got %v", err)
	}
	f.check(t, "pin:11", "PENDING", 1)
	step(t, w, false)
	f.exec(t, `UPDATE telegram_inbox SET status='DONE',payload=NULL,processed_at=now(),lease_until=NULL
		WHERE update_id=990`)
	f.exec(t, "UPDATE team SET chat_id=-707 WHERE id=$1", f.a)
	f.exec(t, `INSERT INTO telegram_inbox(update_id,kind,status,processed_at) VALUES (991,'setup','DONE',now());
		INSERT INTO telegram_setup_hint(update_id,chat_id,reason,run_at)
		VALUES (991,-707,'BOT_RIGHTS',now()+interval '1 minute')`)
	step(t, w, false)
	f.exec(t, "UPDATE telegram_setup_hint SET run_at=now() WHERE update_id=991")
	step(t, f.worker(false, func(_ context.Context, job Job) (int64, error) {
		if job.ChatID != -707 || job.PinMessageID != 0 {
			t.Fatalf("unexpected destination after move: %+v", job)
		}
		return 17, nil
	}), true)
}

func testPinChatChange(t *testing.T, f fixture) {
	f.revision(t, 1)
	step(t, f.worker(false, func(_ context.Context, job Job) (int64, error) {
		// The response is still for the chat selected before the migration.
		f.exec(t, "UPDATE team SET chat_id=-300 WHERE id=$1", f.a)
		return 53, nil
	}), true)
	if p := f.pin(t); p.Status == "DELIVERED" || p.RenderedRevision != nil || p.LastSuccessAt != nil {
		t.Errorf("credited a different chat: %+v", p)
	}
	f.revision(t, 2)
	step(t, Worker{Pool: f.pool, Prepare: func(_ context.Context, job Job) (Request, error) {
		t.Fatalf("unverified destination passed to adapter: %+v", job)
		return Request{}, nil
	}}, true)
	f.check(t, "pin:2", "UNKNOWN", 1)
	f.revision(t, 3)
	step(t, Worker{Pool: f.pool}, false)
	p := f.pin(t)
	if p.Review == nil {
		t.Fatal("no way to check the destination chat")
	}
	ctx := t.Context()
	if err := pgx.BeginFunc(ctx, f.pool, func(tx pgx.Tx) error {
		return (Review{TeamID: f.a, JobID: p.Review.JobID, Attempt: p.Review.Attempt}).Retry(ctx, tx)
	}); err != nil {
		t.Fatal(err)
	}
	step(t, f.worker(false, func(_ context.Context, job Job) (int64, error) {
		if job.ChatID != -300 || job.PinMessageID != 0 || job.DedupeKey != "pin:3" {
			t.Fatalf("wrong replacement: %+v", job)
		}
		return 67, nil
	}), true)
	step(t, Worker{Pool: f.pool}, false)
}

func testPinReviewChat(t *testing.T, f fixture) {
	ctx := t.Context()
	f.revision(t, 1)
	step(t, f.worker(false, func(context.Context, Job) (int64, error) {
		return 0, context.DeadlineExceeded
	}), true)
	before := f.pin(t).Review
	f.exec(t, "UPDATE team SET chat_id=-301 WHERE id=$1", f.a)
	after := f.pin(t).Review
	if before == nil || after == nil || *before == *after {
		t.Fatalf("old form still valid after move: %v -> %v", before, after)
	}
	resolve := func(p *PinAttempt, found bool) error {
		return pgx.BeginFunc(ctx, f.pool, func(tx pgx.Tx) error {
			r := Review{TeamID: f.a, JobID: p.JobID, Attempt: p.Attempt}
			if found {
				return r.Confirm(ctx, tx, 71)
			}
			return r.Retry(ctx, tx)
		})
	}
	for _, found := range []bool{false, true} {
		if err := resolve(before, found); !errors.Is(err, ErrStaleReview) {
			t.Fatalf("old decision accepted: %v", err)
		}
	}
	f.check(t, "pin:1", "UNKNOWN", 1)
	if err := resolve(after, true); err != nil {
		t.Fatal(err)
	}
	// A temporary failure and a new revision must not erase the found pair.
	step(t, f.worker(true, func(context.Context, Job) (int64, error) {
		return 0, context.DeadlineExceeded
	}), true)
	f.revision(t, 2)
	step(t, f.worker(true, func(_ context.Context, job Job) (int64, error) {
		if job.ChatID != -301 || job.PinMessageID != 71 {
			t.Fatalf("lost confirmed pair: %+v", job)
		}
		return 0, nil
	}), true)
	f.check(t, "pin:2", "SENT", 1)
	step(t, Worker{Pool: f.pool}, false)
	f.revision(t, 3)
	step(t, f.worker(true, func(context.Context, Job) (int64, error) {
		return 72, nil // a faulty adapter confirmed a different post
	}), true)
	if p := f.pin(t); p.Status == "DELIVERED" || p.RenderedRevision == nil || *p.RenderedRevision != 2 {
		t.Fatalf("wrong post counted as pinned: %+v", p)
	}
}

func testPinRateLimit(t *testing.T, f fixture) {
	f.revision(t, 1)
	step(t, f.worker(false, func(context.Context, Job) (int64, error) {
		f.revision(t, 2) // concurrent publication while Telegram is answering
		return 0, &RateLimit{RetryAfter: time.Minute}
	}), true)
	f.revision(t, 3)
	f.enqueue(t, Job{TeamID: f.b, Kind: "REFRESH_PIN", DedupeKey: "other"})
	step(t, f.worker(false, func(_ context.Context, job Job) (int64, error) {
		if job.TeamID != f.b {
			t.Fatalf("bypassed retry_after: %+v", job)
		}
		return 42, nil
	}), true)
	step(t, Worker{Pool: f.pool}, false)
	f.check(t, "pin:3", "PENDING", 0)
	f.exec(t, "UPDATE delivery_attempt SET retry_at=now() WHERE retry_at IS NOT NULL")
	step(t, f.worker(false, func(_ context.Context, job Job) (int64, error) {
		if job.DedupeKey != "pin:3" {
			t.Fatalf("retried stale revision: %+v", job)
		}
		return 73, nil
	}), true)
	step(t, Worker{Pool: f.pool}, false)

	// A late 429 cannot change the job after its lease expires. It can
	// still stop a replacement that has only finished preparation.
	ctx := t.Context()
	f.revision(t, 4)
	w := Worker{Pool: f.pool}
	l, err := w.claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.start(ctx, l, true); err != nil {
		t.Fatal(err)
	}
	f.exec(t, "UPDATE delivery_job SET lease_until=now() WHERE id=$1", l.id)
	step(t, Worker{Pool: f.pool, Prepare: func(_ context.Context, job Job) (Request, error) {
		if err := w.finish(ctx, l, failure(&RateLimit{RetryAfter: time.Minute}, true, l.attempt)); !errors.Is(err, errLeaseLost) {
			t.Fatalf("expired worker changed current attempt: %v", err)
		}
		return Request{Edit: true, Send: func(context.Context) (int64, error) {
			t.Fatal("ignored late rate limit")
			return 0, nil
		}}, nil
	}}, true)
	f.check(t, "pin:4", "PENDING", 2)
	step(t, Worker{Pool: f.pool}, false)
}

func testSendBoundary(t *testing.T, f fixture) {
	for _, tc := range []struct {
		name, teamStatus string
		canDeliver, edit bool
		chatID           int64
		status           string
	}{
		{"disconnect", "DISCONNECTED", false, false, -1, "FAILED"},
		{"inactive", "DISCONNECTED", true, true, -1, "FAILED"},
		{"lost rights", "ACTIVE", false, false, -1, "PENDING"},
		{"lost edit rights", "ACTIVE", false, true, -1, "PENDING"},
		{"new chat", "ACTIVE", true, false, -100, "PENDING"},
		{"new chat for edit", "ACTIVE", true, true, -100, "PENDING"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f.exec(t, "TRUNCATE delivery_job, delivery_attempt")
			f.exec(t, "UPDATE team SET status='ACTIVE', bot_can_deliver=true, chat_id=-1 WHERE id=$1", f.a)
			f.enqueue(t, Job{TeamID: f.a, Kind: "REFRESH_PIN", DedupeKey: "prepare"})
			w := Worker{Pool: f.pool, Prepare: func(_ context.Context, job Job) (Request, error) {
				if job.ChatID != -1 {
					t.Fatalf("unexpected chat: %d", job.ChatID)
				}
				f.exec(t, "UPDATE team SET status=$2, bot_can_deliver=$3, chat_id=$4 WHERE id=$1",
					f.a, tc.teamStatus, tc.canDeliver, tc.chatID)
				return Request{Edit: tc.edit, Send: func(context.Context) (int64, error) {
					t.Fatal("sent stale request")
					return 0, nil
				}}, nil
			}}
			step(t, w, true)
			f.check(t, "prepare", tc.status, 1)
			restarted := f.worker(tc.edit, func(_ context.Context, job Job) (int64, error) {
				if job.TeamID == f.a && job.ChatID != tc.chatID {
					t.Fatalf("stale target after migration: %d", job.ChatID)
				}
				return 5, nil
			})
			if tc.chatID == -1 {
				f.enqueue(t, Job{TeamID: f.b, Kind: "NOTICE", DedupeKey: "other"})
				step(t, restarted, true)
				f.check(t, "other", "SENT", 1)
				step(t, restarted, false)
				f.exec(t, "UPDATE team SET bot_can_deliver=true WHERE id=$1", f.a)
			}
			step(t, restarted, tc.status == "PENDING")
			step(t, restarted, false)
		})
	}
}

func testPinRecovery(t *testing.T, f fixture) {
	ctx := t.Context()
	f.exec(t, "UPDATE team SET schedule_revision=1 WHERE id=$1", f.a)
	f.enqueue(t, Job{TeamID: f.a, Kind: "REFRESH_PIN", DedupeKey: "one", Payload: []byte(`{"revision":1}`)})
	w := Worker{Pool: f.pool}
	l, err := w.claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.start(ctx, l, false); err != nil {
		t.Fatal(err)
	}
	f.exec(t, "UPDATE delivery_job SET lease_until=now() WHERE id=$1", l.id)
	f.exec(t, "UPDATE team SET schedule_revision=2 WHERE id=$1", f.a)
	f.enqueue(t, Job{TeamID: f.a, Kind: "REFRESH_PIN", DedupeKey: "two", Payload: []byte(`{"revision":2}`)},
		Job{TeamID: f.a, Kind: "PROMOTED", DedupeKey: "promotion"},
		Job{TeamID: f.b, Kind: "REFRESH_PIN", DedupeKey: "other"})
	restarted := f.worker(false, func(_ context.Context, job Job) (int64, error) {
		if job.DedupeKey == "two" {
			t.Fatal("duplicate creation after a crash")
		}
		return 2, nil
	})
	step(t, restarted, true)
	step(t, restarted, true)
	step(t, restarted, false)
	f.check(t, "promotion", "SENT", 1)
	f.check(t, "other", "SENT", 1)
	f.check(t, "one", "UNKNOWN", 1)
	f.check(t, "two", "PENDING", 0)
	review := Review{TeamID: f.a, JobID: l.id, Attempt: 1}
	if err := pgx.BeginFunc(ctx, f.pool, func(tx pgx.Tx) error {
		return review.Confirm(ctx, tx, 13)
	}); err != nil {
		t.Fatal(err)
	}
	step(t, restarted, true) // adapter requested creation despite the known message
	f.check(t, "two", "FAILED", 1)
	if err := pgx.BeginFunc(ctx, f.pool, func(tx pgx.Tx) error {
		return review.Retry(ctx, tx)
	}); !errors.Is(err, ErrStaleReview) {
		t.Fatalf("stale retry: %v", err)
	}
}
