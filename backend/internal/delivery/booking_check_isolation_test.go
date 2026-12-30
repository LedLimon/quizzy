package delivery_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/LedLimon/quizzy/backend/internal/app"
	"github.com/LedLimon/quizzy/backend/internal/config"
	"github.com/LedLimon/quizzy/backend/internal/games"
	"github.com/LedLimon/quizzy/backend/internal/testutil"
)

func TestBookingCheckIsolation(t *testing.T) {
	f := newReminderClock(t)
	ctx := t.Context()
	stop, err := app.StartTelegram(ctx, f.mux, f.pool, config.Config{ExternalDeliveryEnabled: false})
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	first := strings.TrimPrefix(f.publish("2032-01-07T14:00:00Z", `,"bookingStatus":"CONFIRMED","confirmedSeats":null`), "/games/")
	f.publish("2032-01-07T15:00:00Z", "")
	// A later check in another team, with an admin as the fallback recipient.
	f.exec(`WITH other AS (
		INSERT INTO game(team_id,title,starts_at,time_zone,details,min_to_book,capacity,waitlist_enabled,reminders,status)
		VALUES ($1,'Квиз','2032-01-07 16:00Z','UTC','{}',1,1,true,'{}','PUBLISHED')
		RETURNING team_id,id,starts_at
	)
	INSERT INTO delivery_job(team_id,game_id,kind,dedupe_key,payload,run_at)
	SELECT team_id,id,'BOOKING_CHECK','BOOKING_CHECK:'||id||':1:dayBefore',
		'{"timingVersion":1,"ruleId":"dayBefore"}',starts_at-interval '24 hours' FROM other`, testutil.Bridges)
	f.exec("ALTER TABLE captain_task ADD CONSTRAINT simulated_failure CHECK(game_id <> '" + first + "')")
	f.clock = f.clock.Add(40 * time.Hour)
	if err := f.games.ProcessBookingChecks(ctx); !errors.Is(err, games.ErrBookingCheck) {
		t.Fatal("expected isolated task failure", err)
	}
	f.check(`SELECT count(*)=2 AND count(DISTINCT team_id)=2 FROM delivery_job WHERE kind='BOOKING_CHECK' AND status='SENT'`)
	f.check(`SELECT prebooked AND NOT prebooking_checked FROM game WHERE id=$1`, first)
	f.check(`SELECT count(*)=0 FROM captain_task WHERE game_id=$1`, first)
	f.check(`SELECT count(*)=2 AND bool_and(game_id<>$1 AND status='PENDING') FROM delivery_job WHERE kind='CHECK_BOOKING'`, first)

	// A fresh service must honor the persisted retry time, even with no sender running.
	restarted := games.Service{Pool: f.pool, Access: f.games.Access}
	if err := restarted.ProcessBookingChecks(ctx); err != nil {
		t.Fatal(err)
	}
	var retry time.Time
	if err := f.pool.QueryRow(ctx, `SELECT run_at FROM delivery_job WHERE game_id=$1 AND kind='BOOKING_CHECK'
		AND status='PENDING' AND attempts=1`, first).Scan(&retry); err != nil || !retry.Equal(f.clock.Add(5*time.Second)) {
		t.Fatal("missing retry", retry, err)
	}
	f.clock = retry
	if err := restarted.ProcessBookingChecks(ctx); !errors.Is(err, games.ErrBookingCheck) {
		t.Fatal("expected another task failure", err)
	}
	f.check(`SELECT attempts=2 AND run_at=$2::timestamptz+interval '10 seconds'
		AND (payload->>'scheduledAt')::timestamptz='2032-01-06 14:00Z'
		FROM delivery_job WHERE game_id=$1 AND kind='BOOKING_CHECK'`, first, retry)
	f.exec("ALTER TABLE captain_task DROP CONSTRAINT simulated_failure")
	f.clock = retry.Add(5 * time.Minute)
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := restarted.ProcessBookingChecks(canceled); !errors.Is(err, context.Canceled) {
		t.Fatal("canceled pass", err)
	}
	f.check(`SELECT attempts=2 AND status='PENDING' FROM delivery_job WHERE game_id=$1 AND kind='BOOKING_CHECK'`, first)
	done := make(chan error, 2)
	for _, worker := range []games.Service{f.games, restarted} {
		go func() { done <- worker.ProcessBookingChecks(ctx) }()
	}
	for range 2 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	f.check(`SELECT count(*)=3 AND count(DISTINCT game_id)=3 FROM captain_task WHERE kind='CHECK_BOOKING' AND status='OPEN'`)
	f.check(`SELECT prebooking_checked FROM game WHERE id=$1`, first)
	f.check(`SELECT count(*)=3 AND bool_and(status='SENT' AND last_error IS NULL AND
		attempts=CASE WHEN game_id=$1 THEN 3 ELSE 1 END) FROM delivery_job WHERE kind='BOOKING_CHECK'`, first)
	f.sender.Send = func(_ context.Context, _ int64, text string) (int64, error) {
		f.posts = append(f.posts, text)
		return 77, nil
	}
	f.tick(f.clock.Format(time.RFC3339), 3)
	f.check(`SELECT count(*)=3 AND count(DISTINCT game_id)=3 AND bool_and(status='SENT' AND attempts=1)
		FROM delivery_job WHERE kind='CHECK_BOOKING'`)
}

func TestBookingCheckCancelDuringBackoff(t *testing.T) {
	f := newReminderClock(t)
	path := f.publish("2032-01-07T14:00:00Z", "")
	// Legacy slot. Fail after inserting the task, when enqueueing its notification.
	f.exec(`UPDATE delivery_job SET payload=payload-'scheduledAt' WHERE kind='BOOKING_CHECK';
		ALTER TABLE delivery_job ADD CONSTRAINT reject_notice CHECK(kind<>'CHECK_BOOKING')`)
	f.clock = f.clock.Add(40 * time.Hour)
	if err := f.games.ProcessBookingChecks(t.Context()); !errors.Is(err, games.ErrBookingCheck) {
		t.Fatal("expected isolated outbox failure", err)
	}
	f.check("SELECT count(*)=0 FROM captain_task")
	f.check(`SELECT attempts=1 AND status='PENDING' AND run_at>$1
		AND (payload->>'scheduledAt')::timestamptz='2032-01-06 14:00Z'
		FROM delivery_job WHERE kind='BOOKING_CHECK'`, f.clock)
	f.call("POST", path+"/cancel", `{"expectedVersion":2,"reason":null}`, 200)
	f.exec("ALTER TABLE delivery_job DROP CONSTRAINT reject_notice")
	f.clock = f.clock.Add(time.Hour)
	if err := f.games.ProcessBookingChecks(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.check(`SELECT status='SUPERSEDED' AND attempts=1 FROM delivery_job WHERE kind='BOOKING_CHECK'`)
	f.check("SELECT count(*)=0 FROM captain_task")
	f.check("SELECT count(*)=0 FROM delivery_job WHERE kind='CHECK_BOOKING'")
}

func TestBookingCheckPassLimit(t *testing.T) {
	f := newReminderClock(t)
	f.publish("2032-01-07T14:00:00Z", "")
	f.exec(`ALTER TABLE captain_task ADD CONSTRAINT reject_task CHECK (false);
		UPDATE delivery_job SET attempts=12 WHERE kind='BOOKING_CHECK';
		INSERT INTO delivery_job(team_id,game_id,kind,dedupe_key,run_at)
		SELECT team_id,id,'BOOKING_CHECK','stale:'||n,'2032-01-06 15:00Z'
		FROM game CROSS JOIN generate_series(1,100) n`)
	// Even a pass longer than the retry delay must visit the failing ID only once.
	f.clock = f.clock.Add(40 * time.Hour)
	f.games.Access.Now = func() time.Time {
		f.clock = f.clock.Add(time.Minute)
		return f.clock
	}
	if err := f.games.ProcessBookingChecks(t.Context()); !errors.Is(err, games.ErrBookingCheck) {
		t.Fatal(err)
	}
	f.check(`SELECT attempts=13 AND status='PENDING' AND run_at<=$1 FROM delivery_job
		WHERE kind='BOOKING_CHECK' AND payload->>'ruleId'='dayBefore'`, f.clock)
	f.check(`SELECT count(*)=99 FROM delivery_job WHERE kind='BOOKING_CHECK' AND status='SUPERSEDED'`)
	f.pool.Close()
	if err := f.games.ProcessBookingChecks(t.Context()); err == nil || errors.Is(err, games.ErrBookingCheck) {
		t.Fatal("unavailable pool must abort the pass", err)
	}
}
