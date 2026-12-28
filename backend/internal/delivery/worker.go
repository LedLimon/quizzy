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
	Pool  *pgxpool.Pool
	Kind  string           // empty accepts all jobs
	kinds []string         // notification workers only claim the events they support
	now   func() time.Time // optional application clock, never used for leases
	// Prepare reads fresh state without sending anything. With PinMessageID
	// set, verify the bot's post in this chat and prepare an in-place update.
	Prepare func(context.Context, Job) (Request, error)
}

type Request struct {
	// Set Edit only for an idempotent edit of a known message. Send must
	// honor the context and must never fall back to creating another post.
	// Pin runs after the new message ID is durable. Omit it for edits
	// of a confirmed pin or adapters that already guarantee pinning.
	Edit    bool
	Send    func(context.Context) (messageID int64, err error)
	Pin     func(context.Context, int64) error
	PinHash []byte
	notice  *notification
}

// The adapter may report a definite rejection. All other errors after
// starting a new message are ambiguous, including transport timeouts.
var (
	ErrAccessDenied = errors.New("delivery access denied")
	ErrPermanent    = errors.New("permanent delivery failure")
	ErrNotSent      = errors.New("temporary failure before delivery")
	ErrPinDeleted   = errors.New("pin message no longer exists")
)

// RateLimit represents a confirmed Telegram 429 with its retry_after.
type RateLimit struct{ RetryAfter time.Duration }

func (*RateLimit) Error() string { return "delivery rate limited" }

// Run drains ready work at startup and polls when idle. Run one copy per
// desired concurrency slot; a busy team is skipped by the other workers.
func (w Worker) Run(ctx context.Context) error {
	var nextCheck time.Time
	idle := 30 * time.Second
	if w.Kind == "REFRESH_PIN" {
		idle = 300 * time.Millisecond
	} else if len(w.kinds) > 0 {
		idle = time.Second
	}
	for {
		if w.Kind == "REFRESH_PIN" && time.Now().After(nextCheck) {
			if err := w.Refresh(ctx, ""); err != nil {
				return err
			}
			nextCheck = time.Now().Add(30 * time.Second)
		}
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
			case <-time.After(idle):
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
	if l.checkChat {
		return true, w.finish(ctx, l, outcome{status: "UNKNOWN", reason: "check pin in current chat"})
	}
	if w.Prepare == nil {
		return true, w.finish(ctx, l, failure(ErrNotSent, true, l.attempt))
	}
	req, err := w.Prepare(ctx, l.Job)
	if err != nil {
		return true, w.finish(ctx, l, l.failure(err, true))
	}
	if l.PinMessageID > 0 && !req.Edit {
		return true, w.finish(ctx, l, outcome{status: "FAILED", reason: "existing pin requires edit"})
	}
	if req.Send == nil {
		return true, w.finish(ctx, l, failure(ErrNotSent, true, l.attempt))
	}
	l.notice = req.notice
	if err := w.start(ctx, l, req.Edit); errors.Is(err, errSkipped) {
		return true, nil
	} else if err != nil {
		return true, err
	}
	id, err := req.Send(ctx)
	result := outcome{status: "SENT", messageID: id, pinHash: req.PinHash}
	if err != nil {
		if l.notice != nil && l.notice.chatID > 0 && errors.Is(err, ErrAccessDenied) {
			// A definite DM refusal is safe to reroute. A new claim must
			// check the task, captain and group again, even for this fallback.
			return true, w.finish(ctx, l, outcome{status: "PENDING", deniedDM: l.notice.chatID, dmVersion: l.notice.dmVersion})
		}
		if errors.Is(err, ErrPinDeleted) && l.PinMessageID > 0 && !l.manualPin {
			// A fresh claim checks the current revision, rights and chat
			// before crossing the non-idempotent send boundary again.
			return true, w.observePin(ctx, l, 0)
		}
		result = l.failure(err, req.Edit)
	} else if l.PinMessageID > 0 && id != 0 && id != l.PinMessageID {
		result = outcome{status: "FAILED", reason: "unexpected pin message ID"}
	} else if l.PinMessageID > 0 {
		result.messageID = l.PinMessageID
	} else if id <= 0 && (!req.Edit || l.Kind == "REFRESH_PIN") {
		result = outcome{status: "UNKNOWN", reason: "missing message ID"}
	}
	if result.status == "SENT" && req.Pin != nil {
		if !req.Edit {
			if err := w.observePin(ctx, l, id); err != nil {
				return true, err
			}
		}
		// The first HTTP call may have raced a migration or a newer
		// schedule. Revalidate before issuing a second external request.
		if err := w.start(ctx, l, true); errors.Is(err, errSkipped) {
			return true, nil
		} else if err != nil {
			return true, err
		}
		if err := req.Pin(ctx, result.messageID); err != nil {
			result = l.failure(err, true)
		}
	}
	return true, w.finish(ctx, l, result)
}

type outcome struct {
	status      string
	reason      string
	delay       time.Duration
	messageID   int64
	rateLimited bool
	pinHash     []byte
	deniedDM    int64
	dmVersion   int64
}

// A definitive rejection of an operator-supplied target requires a new
// decision. Do not retry the same number or create a replacement unaided.
func (l lease) failure(err error, safeToRepeat bool) outcome {
	if errors.Is(err, ErrPinDeleted) {
		err = ErrPermanent
	}
	if l.manualPin && l.PinMessageID > 0 && errors.Is(err, ErrPermanent) {
		return outcome{status: "UNKNOWN", reason: "check rejected pin number"}
	}
	return failure(err, safeToRepeat, l.attempt)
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
		return outcome{status: "PENDING", reason: limit.Error(), delay: max(limit.RetryAfter, backoff(attempt)), rateLimited: true}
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
