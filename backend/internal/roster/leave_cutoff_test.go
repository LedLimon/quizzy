package roster_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/LedLimon/quizzy/backend/internal/roster"
	"github.com/LedLimon/quizzy/backend/internal/testutil"
)

func TestRosterLeaveBoundary(t *testing.T) {
	pool, svc := fixedClock(t)
	for _, until := range []string{"61 minutes", "60 minutes", "59 minutes"} {
		t.Run(until, func(t *testing.T) {
			id := game(t, pool, 1)
			exec(t, pool, `UPDATE game SET starts_at='2035-01-01 12:00Z'::timestamptz+$2::text::interval,
				booking_status='CONFIRMED',confirmed_seats=1 WHERE id=$1`, id, until)
			main := join(t, svc, roster.JoinCommand{Command: command(id, julia)}).Registration.ID
			head := join(t, svc, roster.JoinCommand{Command: command(id, peter)}).Registration.ID
			last := join(t, svc, roster.JoinCommand{Command: command(id, testutil.Dima)}).Registration.ID
			leave(t, svc, roster.LeaveCommand{Command: command(id, testutil.Dima), RegistrationID: last, ExpectedStatus: "WAITLIST"})
			self := roster.LeaveCommand{Command: command(id, julia), RegistrationID: main,
				ExpectedStatus: "MAIN", ExpectedWarnBeforeLeave: true}
			if until == "61 minutes" {
				leave(t, svc, self)
			} else {
				if _, err := svc.Leave(t.Context(), self); !errors.Is(err, roster.ErrLeaveRequiresCaptain) {
					t.Fatalf("late confirmation: %v", err)
				}
				if len(offers(t, pool, id)) != 0 {
					t.Fatal("late confirmation released a seat")
				}
				leave(t, svc, roster.LeaveCommand{Command: command(id, testutil.Dima), RegistrationID: main, Reason: "BY_REQUEST"})
			}
			held := offers(t, pool, id)
			if len(held) != 1 || held[head] == "" {
				t.Fatal("expected exactly one offer to the first waiter")
			}
		})
	}
}

func TestRosterLeaveCutoffAfterLock(t *testing.T) {
	pool, svc := database(t)
	id := game(t, pool, 1)
	main := join(t, svc, roster.JoinCommand{Command: command(id, julia)})
	waiting := join(t, svc, roster.JoinCommand{Command: command(id, peter)})
	self := roster.LeaveCommand{Command: command(id, julia), RegistrationID: main.Registration.ID, ExpectedStatus: "MAIN"}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	locker, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer locker.Rollback(t.Context())
	if _, err := locker.Exec(ctx, "SELECT id FROM game WHERE id=$1 FOR UPDATE", id); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() {
		_, err := svc.Leave(ctx, self)
		result <- err
	}()
	for {
		var blocked bool
		if err := pool.QueryRow(ctx, "SELECT EXISTS (SELECT FROM pg_stat_activity WHERE $1=ANY(pg_blocking_pids(pid)))",
			locker.Conn().PgConn().PID()).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		if blocked {
			break
		}
		select {
		case err := <-result:
			t.Fatalf("leave did not wait for game row: %v", err)
		case <-time.After(10 * time.Millisecond):
		}
	}
	// Both the old start and the writer's transaction timestamp would allow leaving.
	if _, err := locker.Exec(ctx, "UPDATE game SET starts_at=clock_timestamp()+interval '1 hour' WHERE id=$1", id); err != nil {
		t.Fatal(err)
	}
	if err := locker.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-result; !errors.Is(err, roster.ErrLeaveRequiresCaptain) {
		t.Fatalf("rescheduled during leave: %v", err)
	}
	var unchanged bool
	err = pool.QueryRow(ctx, `
		SELECT g.roster_version=2 AND t.schedule_revision=2
			AND (SELECT status='MAIN' FROM registration WHERE id=$2)
			AND (SELECT status='WAITLIST' AND queue_seq=2 FROM registration WHERE id=$3)
			AND (SELECT count(*)=1 FROM captain_task WHERE game_id=$1 AND kind='BOOK_NOW' AND status='OPEN' AND version=1)
			AND NOT EXISTS (SELECT FROM delivery_job WHERE game_id=$1 AND kind NOT IN ('BOOK_NOW','REFRESH_PIN'))
			AND NOT EXISTS (SELECT FROM audit_log WHERE entity_id=$1 AND action='REGISTRATION_LEFT')
		FROM game g JOIN team t ON t.id=g.team_id WHERE g.id=$1`,
		id, main.Registration.ID, waiting.Registration.ID).Scan(&unchanged)
	if err != nil || !unchanged {
		t.Fatalf("rejected leave changed roster, tasks or deliveries: %v", err)
	}

	exec(t, pool, "UPDATE game SET booking_status='DECLINED' WHERE id=$1", id)
	self.Command = command(id, julia)
	if _, err := svc.Leave(ctx, self); !errors.Is(err, roster.ErrLeaveRequiresCaptain) {
		t.Fatalf("declined booking: %v", err)
	}
	exec(t, pool, "UPDATE game SET starts_at=clock_timestamp() WHERE id=$1", id)
	for _, cmd := range []roster.LeaveCommand{
		{Command: command(id, peter), RegistrationID: waiting.Registration.ID},
		{Command: command(id, testutil.Dima), RegistrationID: main.Registration.ID, Reason: "BY_REQUEST"},
	} {
		if _, err := svc.Leave(ctx, cmd); !errors.Is(err, roster.ErrClosed) {
			t.Fatalf("leave at kickoff: %v", err)
		}
	}
}
