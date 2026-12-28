package delivery

import (
	"context"
	"errors"
	"math/rand/v2"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Worker struct {
	Pool *pgxpool.Pool
	// Prepare reads fresh state without sending anything. It may choose an
	// edit or a new message dynamically, e.g. when repairing a deleted pin.
	Prepare func(context.Context, Job) (Request, error)
}

type Request struct {
	// Set Edit only for an idempotent edit of a known message. Send must
	// honor the context and must never fall back to creating another post.
	Edit bool
	Send func(context.Context) (messageID int64, err error)
}

// The adapter may report a definite rejection. All other errors after
// starting a new message are ambiguous, including transport timeouts.
var (
	ErrAccessDenied = errors.New("delivery access denied")
	ErrPermanent    = errors.New("permanent delivery failure")
	ErrNotSent      = errors.New("temporary failure before delivery")
)

// RateLimit represents a confirmed Telegram 429 with its retry_after.
type RateLimit struct{ RetryAfter time.Duration }

func (*RateLimit) Error() string { return "delivery rate limited" }

// Run drains ready work at startup and polls when idle. Run one copy per
// desired concurrency slot; a busy team is skipped by the other workers.
func (w Worker) Run(ctx context.Context) error {
	for {
		worked, err := w.RunOnce(ctx)
		if errors.Is(err, errLeaseLost) {
			continue // the next poll recovers the job or observes its new owner
		}
		if err != nil {
			return err
		}
		if !worked {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(30 * time.Second):
			}
		}
	}
}

// RunOnce handles at most one ready job. Delivery failures are recorded on
// that job; an error returned here means the worker could not persist progress.
func (w Worker) RunOnce(ctx context.Context) (bool, error) {
	if err := w.recoverExpired(ctx); err != nil {
		return false, err
	}
	// Budget for both preparation and I/O, well within the one-minute lease.
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	l, err := w.claim(ctx)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	req, err := w.Prepare(ctx, l.Job)
	if err != nil {
		return true, w.finish(ctx, l, failure(err, true, l.attempt))
	}
	if l.PinMessageID > 0 && !req.Edit {
		return true, w.finish(ctx, l, outcome{status: "FAILED", reason: "existing pin requires edit"})
	}
	if err := w.start(ctx, l, req.Edit); errors.Is(err, errSkipped) {
		return true, nil
	} else if err != nil {
		return true, err
	}
	id, err := req.Send(ctx)
	result := outcome{status: "SENT", messageID: id}
	if err != nil {
		result = failure(err, req.Edit, l.attempt)
	} else if !req.Edit && id <= 0 {
		result = outcome{status: "UNKNOWN", reason: "missing message ID"}
	} else if req.Edit && l.PinMessageID > 0 {
		result.messageID = l.PinMessageID
	}
	return true, w.finish(ctx, l, result)
}

type outcome struct {
	status    string
	reason    string
	delay     time.Duration
	messageID int64
}

// Store only safe reasons. Raw HTTP errors may include bot tokens or chat data.
func failure(err error, safeToRepeat bool, attempt int) outcome {
	var limit *RateLimit
	switch {
	case errors.Is(err, ErrAccessDenied):
		return outcome{status: "FAILED", reason: ErrAccessDenied.Error()}
	case errors.Is(err, ErrPermanent):
		return outcome{status: "FAILED", reason: ErrPermanent.Error()}
	case errors.As(err, &limit):
		return outcome{status: "PENDING", reason: limit.Error(), delay: max(limit.RetryAfter, backoff(attempt))}
	case safeToRepeat || errors.Is(err, ErrNotSent):
		return outcome{status: "PENDING", reason: "temporary failure", delay: backoff(attempt)}
	}
	reason := "send result unconfirmed"
	if errors.Is(err, context.DeadlineExceeded) {
		reason = "send timed out"
	} else if errors.Is(err, context.Canceled) {
		reason = "send interrupted"
	}
	return outcome{status: "UNKNOWN", reason: reason}
}

func backoff(attempt int) time.Duration {
	base := time.Second << min(attempt-1, 8)
	return base + rand.N(base/2)
}
