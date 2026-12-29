package roster_test

import (
	"errors"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/LedLimon/quizzy/backend/internal/roster"
	"github.com/LedLimon/quizzy/backend/internal/testutil"
)

// Return the pending offer for each registration, across all connections.
func offers(t *testing.T, pool *pgxpool.Pool, gameID string) map[string]string {
	t.Helper()
	rows, err := pool.Query(t.Context(), `
		SELECT id, seat_offer_id FROM registration WHERE game_id=$1 AND seat_offer_id IS NOT NULL`, gameID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	got := make(map[string]string)
	for rows.Next() {
		var id, offer string
		if err := rows.Scan(&id, &offer); err != nil {
			t.Fatal(err)
		}
		got[id] = offer
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return got
}

func TestLateVacancy(t *testing.T) {
	pool, svc := database(t)
	id := game(t, pool, 1)
	exec(t, pool, "UPDATE game SET starts_at=clock_timestamp()+interval '23 hours 59 minutes' WHERE id=$1", id)
	first := join(t, svc, roster.JoinCommand{Command: command(id, julia)})
	waiter := join(t, svc, roster.JoinCommand{Command: command(id, peter)})
	remove := roster.LeaveCommand{Command: command(id, testutil.Dima), RegistrationID: first.Registration.ID, Reason: "BY_REQUEST"}
	// A failed pin refresh must roll back both the removal and the new offer.
	exec(t, pool, "ALTER TABLE delivery_job ADD CONSTRAINT stop_refresh CHECK (kind <> 'REFRESH_PIN') NOT VALID")
	if _, err := svc.Leave(t.Context(), remove); err == nil || len(offers(t, pool, id)) != 0 {
		t.Fatalf("partial removal after refresh failure: %v", err)
	}
	exec(t, pool, "ALTER TABLE delivery_job DROP CONSTRAINT stop_refresh")
	got := leave(t, svc, remove)
	if got.Roster.MainCount != 0 || got.Roster.WaitingCount != 1 {
		t.Fatalf("23h59m: expected a held seat and an unconfirmed waiter, got %+v", got.Roster)
	}
	held := offers(t, pool, id)
	if held[waiter.Registration.ID] == "" {
		t.Fatalf("missing offer: %v", held)
	}
	// Reconnect with a new service. Even moving kickoff back beyond a day
	// must not implicitly accept a pending offer on the next signup.
	pool.Close()
	restarted, err := pgxpool.NewWithConfig(t.Context(), pool.Config())
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	svc = roster.Service{DB: restarted, Access: svc.Access}
	svc.Access.Pool = restarted
	if replay := leave(t, svc, remove); !reflect.DeepEqual(replay, got) {
		t.Fatalf("replayed removal: %+v", replay)
	}
	exec(t, restarted, "UPDATE game SET starts_at=clock_timestamp()+interval '2 days' WHERE id=$1", id)
	if r := join(t, svc, roster.JoinCommand{Command: command(id, julia)}); r.Registration.Status != "WAITLIST" ||
		r.Roster.MainCount != 0 || !reflect.DeepEqual(offers(t, restarted, id), held) {
		t.Fatalf("offer lost on restart or reschedule: %+v", r)
	}
	var clean bool
	err = restarted.QueryRow(t.Context(), `
		SELECT NOT EXISTS (SELECT FROM delivery_job WHERE game_id=$1 AND kind='PROMOTED')
			AND (SELECT count(*) FROM delivery_job WHERE game_id=$1 AND kind='SEAT_OFFER'
				AND payload->>'registrationId'=$2 AND payload->>'offerId'=$3)=1
			AND NOT EXISTS (SELECT FROM captain_task WHERE game_id=$1 AND kind='BOOK_NOW' AND status='OPEN')
			AND (SELECT count(*) FROM audit_log WHERE entity_id=$1 AND changes ? 'offered')=1`,
		id, waiter.Registration.ID, held[waiter.Registration.ID]).Scan(&clean)
	if err != nil || !clean {
		t.Fatalf("unexpected effects: %v", err)
	}
}

func fixedClock(t *testing.T) (*pgxpool.Pool, roster.Service) {
	t.Helper()
	pool, svc := database(t)
	// Freeze only the command connection's SQL clock, so the exact boundary
	// cannot move between seeding the game and acquiring its lock.
	conn, err := pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Release)
	if _, err := conn.Exec(t.Context(), `
		CREATE FUNCTION public.clock_timestamp() RETURNS timestamptz LANGUAGE sql
			AS $$ SELECT '2035-01-01 12:00Z'::timestamptz $$;
		SET search_path = public, pg_catalog`); err != nil {
		t.Fatal(err)
	}
	svc.DB = conn
	return pool, svc
}

func TestAllocationBoundary(t *testing.T) {
	pool, svc := fixedClock(t)
	for _, tc := range []struct {
		until string
		auto  bool
	}{
		{"25 hours", true},
		{"24 hours", true},
		{"23 hours 59 minutes", false},
	} {
		t.Run(tc.until, func(t *testing.T) {
			id := game(t, pool, 1)
			exec(t, pool, `UPDATE game SET starts_at='2035-01-01 12:00Z'::timestamptz+$2::text::interval WHERE id=$1`, id, tc.until)
			main := join(t, svc, roster.JoinCommand{Command: command(id, julia)})
			head := join(t, svc, roster.JoinCommand{Command: command(id, peter)})
			next := join(t, svc, roster.JoinCommand{Command: command(id, testutil.Dima)})
			join(t, svc, roster.JoinCommand{Command: command(id, testutil.Dima), Add: &roster.Addition{GuestName: "Гость"}})
			leave(t, svc, roster.LeaveCommand{Command: command(id, peter), RegistrationID: head.Registration.ID})
			cmd := roster.LeaveCommand{Command: command(id, julia), RegistrationID: main.Registration.ID}
			for range 2 {
				leave(t, svc, cmd)
			}
			var ok bool
			err := pool.QueryRow(t.Context(), `
				SELECT (status='MAIN')=$3 AND (seat_offer_id IS NULL)=$3
					AND coalesce(promoted_at, seat_offered_at)='2035-01-01 12:00Z'
					AND (SELECT count(*) FROM delivery_job WHERE game_id=$1 AND kind='PROMOTED')=$3::boolean::int
					AND (SELECT count(*) FROM delivery_job WHERE game_id=$1 AND kind='PROMOTED'
						AND payload->>'registrationId'=$2::uuid::text)=$3::boolean::int
				FROM registration WHERE game_id=$1 AND id=$2`, id, next.Registration.ID, tc.auto).Scan(&ok)
			if err != nil || !ok {
				t.Fatalf("wrong FIFO allocation or duplicate promotion: %v", err)
			}
		})
	}
}

func TestConcurrentSeatOffers(t *testing.T) {
	pool, svc := database(t)
	id := game(t, pool, 6)
	exec(t, pool, "UPDATE game SET starts_at=clock_timestamp()+interval '1 hour' WHERE id=$1", id)
	guest := func() roster.JoinCommand {
		return roster.JoinCommand{Command: command(id, testutil.Dima), Add: &roster.Addition{GuestName: "Саша"}}
	}
	for range 6 {
		join(t, svc, guest())
	}
	first := join(t, svc, roster.JoinCommand{Command: command(id, julia)}).Registration.ID
	second := join(t, svc, guest()).Registration.ID
	third := join(t, svc, roster.JoinCommand{Command: command(id, peter)}).Registration.ID
	expand := roster.LimitsCommand{Command: command(id, testutil.Dima), ExpectedVersion: 1, Capacity: 8, WaitlistEnabled: true}
	type result struct {
		r   roster.RosterResult
		err error
	}
	start, done := make(chan struct{}), make(chan result, 3)
	for range 2 {
		go func() {
			<-start
			r, err := svc.ChangeLimits(t.Context(), expand)
			done <- result{r, err}
		}()
	}
	go func() {
		<-start
		r, err := svc.Join(t.Context(), guest())
		done <- result{r, err}
	}()
	close(start)
	for range 3 {
		got := <-done
		if got.err != nil || got.r.Roster.MainCount != 6 || got.r.Registration != nil && got.r.Registration.Status != "WAITLIST" {
			t.Fatalf("concurrent change: %+v", got)
		}
	}
	held := offers(t, pool, id)
	if len(held) != 2 || held[first] == "" || held[second] == "" || held[first] == held[second] {
		t.Fatalf("expected two independent offers: %v", held)
	}
	if r := join(t, svc, roster.JoinCommand{Command: command(id, peter)}); r.Registration.Status != "WAITLIST" ||
		*r.Registration.Position != 3 || r.RosterVersion != 11 {
		t.Fatalf("third waiter bypassed queue: %+v", r)
	}
	shrink := roster.LimitsCommand{Command: command(id, testutil.Dima), ExpectedVersion: 2, Capacity: 7, WaitlistEnabled: true}
	if _, err := svc.ChangeLimits(t.Context(), shrink); !errors.Is(err, roster.ErrCapacity) {
		t.Fatalf("shrank below held seats: %v", err)
	}
	leave(t, svc, roster.LeaveCommand{Command: command(id, julia), RegistrationID: first})
	if current := offers(t, pool, id); len(current) != 2 || current[second] != held[second] || current[third] == "" || current[third] == held[first] {
		t.Fatalf("wrong handoff: %v -> %v", held, current)
	}
}
