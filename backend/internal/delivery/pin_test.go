package delivery

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
)

func (f fixture) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := f.pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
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
			f.exec(t, "TRUNCATE delivery_job")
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
