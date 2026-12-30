package roster_test

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/LedLimon/quizzy/backend/internal/identity"
	"github.com/LedLimon/quizzy/backend/internal/roster"
	"github.com/LedLimon/quizzy/backend/internal/storage"
	"github.com/LedLimon/quizzy/backend/internal/teams"
	"github.com/LedLimon/quizzy/backend/internal/testutil"
)

type members struct{}

func (members) IsMember(context.Context, int64, int64) (bool, error) { return true, nil }

const players = 20

func database(t *testing.T) (*pgxpool.Pool, roster.Service) {
	t.Helper()
	ctx := t.Context()
	cfg, err := pgxpool.ParseConfig(testutil.Postgres(t))
	if err != nil {
		t.Fatal(err)
	}
	// storage.Open caps production at 16. Reserve one connection per
	// concurrent transaction plus room for out-of-transaction access checks.
	cfg.MaxConns = players + 4
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := storage.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	testutil.TwoTeams(t, pool)
	return pool, roster.Service{DB: pool, Access: teams.Access{Pool: pool, Members: members{}, Now: time.Now}}
}

func game(t *testing.T, pool *pgxpool.Pool, capacity int) string {
	t.Helper()
	var id string
	err := pool.QueryRow(t.Context(), `
		INSERT INTO game(team_id, captain_id, title, starts_at, time_zone, details,
			min_to_book, capacity, waitlist_enabled, reminders, status)
		SELECT team_id, id, 'Квиз', now() + interval '2 days', 'Europe/Moscow', '{}',
			least(4, $3::int), $3, true, '{}', 'PUBLISHED'
		FROM team_member WHERE team_id = $1 AND user_id = $2 RETURNING id`,
		testutil.North, testutil.Dima, capacity).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func command(gameID, userID string) roster.Command {
	return roster.Command{TeamID: testutil.North, GameID: gameID, Caller: roster.Callback(userID), Key: uuid.NewString()}
}

func TestRosterConcurrency(t *testing.T) {
	pool, svc := database(t)
	ctx := t.Context()
	id := game(t, pool, 6)
	rows, err := pool.Query(ctx, `
		WITH users AS (
			INSERT INTO app_user(telegram_user_id, name)
			SELECT 6000000000 + n, 'Саша' FROM generate_series(1, $2::int) n RETURNING id, name
		)
		INSERT INTO team_member(team_id, user_id, display_name, verified_at)
		SELECT $1, id, name, now() FROM users RETURNING user_id`, testutil.North, players)
	if err != nil {
		t.Fatal(err)
	}
	users, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(users) != players {
		t.Fatalf("seeded %d players: %v", len(users), err)
	}

	var conns [players]*pgxpool.Conn
	for i := range conns {
		conns[i], err = pool.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer conns[i].Release()
	}
	var results [players]roster.RosterResult
	var errs [players]error
	var ready, done sync.WaitGroup
	start := make(chan struct{})
	ready.Add(players)
	for i, user := range users {
		local := svc
		local.DB = conns[i]
		cmd := roster.JoinCommand{Command: command(id, user)}
		done.Go(func() {
			ready.Done()
			<-start
			results[i], errs[i] = local.Join(ctx, cmd)
		})
	}
	ready.Wait()
	close(start)
	done.Wait()

	positions := make(map[int]bool)
	for i, result := range results {
		if errs[i] != nil {
			t.Fatalf("join %d: %v", i, errs[i])
		}
		r := result.Registration
		if r.Status == "MAIN" && r.Position == nil {
			continue
		}
		if r.Status != "WAITLIST" || r.Position == nil || *r.Position < 1 || *r.Position > 14 || positions[*r.Position] {
			t.Fatalf("invalid result %d: %+v", i, r)
		}
		positions[*r.Position] = true
	}

	var main, waiting, ordered, version, revision, audits, jobs, tasks int
	err = pool.QueryRow(ctx, `
		SELECT count(*) FILTER (WHERE status='MAIN'), count(*) FILTER (WHERE status='WAITLIST'),
			count(*) FILTER (WHERE (status='MAIN') = (queue_seq <= 6)),
			(SELECT roster_version FROM game WHERE id=$1),
			(SELECT schedule_revision FROM team WHERE id=$2),
			(SELECT count(*) FROM audit_log WHERE entity_id=$1),
			(SELECT count(*) FROM delivery_job WHERE game_id=$1 AND kind='REFRESH_PIN'),
			(SELECT count(*) FROM captain_task WHERE game_id=$1 AND kind='BOOK_NOW' AND status='OPEN')
		FROM registration WHERE game_id=$1`, id, testutil.North).
		Scan(&main, &waiting, &ordered, &version, &revision, &audits, &jobs, &tasks)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%d independent connections: %d MAIN, %d WAITLIST, %d BOOK_NOW", len(conns), main, waiting, tasks)
	if main != 6 || waiting != 14 || ordered != players || len(positions) != waiting ||
		version != players || revision != players || audits != players || jobs != players || tasks != 1 {
		t.Fatalf("ordered=%d positions=%v version=%d revision=%d audits=%d jobs=%d", ordered, positions, version, revision, audits, jobs)
	}

	t.Run("FIFO and delayed retries", func(t *testing.T) {
		id := game(t, pool, 6)
		var cmds [11]roster.JoinCommand
		var joined [11]roster.RosterResult
		for i := range cmds {
			cmds[i] = roster.JoinCommand{Command: command(id, users[i])}
			joined[i] = join(t, svc, cmds[i])
		}
		entry := func(i int) string { return joined[i].Registration.ID }
		again := func(i int) roster.RosterResult {
			return join(t, svc, roster.JoinCommand{Command: command(id, users[i])})
		}
		if got := again(7); got.Registration.ID != entry(7) || *got.Registration.Position != 2 || got.RosterVersion != 11 {
			t.Fatalf("new key moved existing member: %+v", got)
		}

		// Remove the middle and then the head. Only active waiters count.
		old := roster.LeaveCommand{Command: command(id, users[8]), RegistrationID: entry(8)}
		left := leave(t, svc, old)
		if got := again(9); *got.Registration.Position != 3 || got.Roster.WaitingCount != 4 {
			t.Fatalf("gap in waitlist: %+v", got)
		}
		leave(t, svc, roster.LeaveCommand{Command: command(id, users[6]), RegistrationID: entry(6)})
		replaced := leave(t, svc, roster.LeaveCommand{Command: command(id, users[0]), RegistrationID: entry(0)})
		if replaced.Roster.MainCount != 6 || replaced.Roster.WaitingCount != 2 ||
			replaced.RosterVersion != 14 || again(7).Registration.Status != "MAIN" {
			t.Fatalf("replacement: %+v", replaced)
		}
		if got := join(t, svc, cmds[7]); !reflect.DeepEqual(got, joined[7]) {
			t.Fatalf("lost original join response after promotion: %+v", got)
		}
		rejoined := again(8)
		if rejoined.Registration.ID == entry(8) || *rejoined.Registration.Position != 3 {
			t.Fatalf("rejoin: %+v", rejoined)
		}
		if got := leave(t, svc, old); !reflect.DeepEqual(got, left) {
			t.Fatalf("lost original leave response: %+v", got)
		}
		changed := old
		changed.RegistrationID = rejoined.Registration.ID
		if _, err := svc.Leave(ctx, changed); !errors.Is(err, identity.ErrConflict) {
			t.Fatalf("same key, different registration: %v", err)
		}
		old.Key = uuid.NewString()
		if _, err := svc.Leave(ctx, old); !errors.Is(err, roster.ErrStale) {
			t.Fatalf("stale registration: %v", err)
		}

		limits := roster.LimitsCommand{Command: command(id, testutil.Dima), ExpectedVersion: 1, Capacity: 6}
		if _, err := svc.ChangeLimits(ctx, limits); !errors.Is(err, roster.ErrWaitlistNotEmpty) {
			t.Fatalf("disabled non-empty waitlist: %v", err)
		}
		limits.Key, limits.Capacity, limits.WaitlistEnabled = uuid.NewString(), 5, true
		if _, err := svc.ChangeLimits(ctx, limits); !errors.Is(err, roster.ErrCapacity) {
			t.Fatalf("shrunk below lineup: %v", err)
		}
		limits.Key, limits.Capacity = uuid.NewString(), 8
		for range 2 {
			got, err := svc.ChangeLimits(ctx, limits)
			if err != nil || got.Roster != (roster.Counts{MainCount: 8, Capacity: 8, WaitingCount: 1, CanWaitlist: true}) || got.RosterVersion != 16 {
				t.Fatalf("raise or replay: %+v %v", got, err)
			}
		}
		limits.Key = uuid.NewString()
		if _, err := svc.ChangeLimits(ctx, limits); !errors.Is(err, roster.ErrVersion) {
			t.Fatalf("stale settings: %v", err)
		}
		if got := again(8); got.Registration.ID != rejoined.Registration.ID || *got.Registration.Position != 1 {
			t.Fatalf("new registration lost its place: %+v", got)
		}
		var notified, history int
		err := pool.QueryRow(ctx, `
			SELECT count(*), count(*) FILTER (WHERE r.id IN ($2,$3,$4) AND r.promoted_at IS NOT NULL
				AND r.status='MAIN' AND j.payload->>'memberId'=r.member_id::text),
				(SELECT count(*) FROM registration WHERE game_id=$1 AND status='LEFT' AND left_at IS NOT NULL)
			FROM delivery_job j LEFT JOIN registration r ON r.id::text=j.payload->>'registrationId'
			WHERE j.game_id=$1 AND j.kind='PROMOTED'`, id, entry(7), entry(9), entry(10)).
			Scan(&jobs, &notified, &history)
		if err != nil || jobs != 3 || notified != 3 || history != 3 {
			t.Fatalf("promotions=%d notified=%d history=%d err=%v", jobs, notified, history, err)
		}
	})
}

func join(t *testing.T, svc roster.Service, cmd roster.JoinCommand) roster.RosterResult {
	t.Helper()
	got, err := svc.Join(t.Context(), cmd)
	if err != nil || got.Registration == nil || got.Registration.ID == "" {
		t.Fatalf("join: %+v %v", got, err)
	}
	return got
}

func leave(t *testing.T, svc roster.Service, cmd roster.LeaveCommand) roster.RosterResult {
	t.Helper()
	got, err := svc.Leave(t.Context(), cmd)
	if err != nil || got.Registration.Status != "LEFT" || got.Registration.ID != cmd.RegistrationID {
		t.Fatalf("leave: %+v %v", got, err)
	}
	return got
}

// An exclusive team operation must be able to update membership
// while an HTTP signup is waiting for the team key.
func TestRosterConcurrencyTeamLockOrder(t *testing.T) {
	pool, svc := database(t)
	id := game(t, pool, 6)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	callback, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer callback.Rollback(t.Context())
	if _, err := callback.Exec(ctx, "SELECT id FROM team WHERE id=$1 FOR UPDATE", testutil.North); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() {
		_, err := svc.Join(ctx, roster.JoinCommand{Command: command(id, julia)})
		result <- err
	}()
	for {
		var blocked bool
		if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT FROM pg_stat_activity WHERE $1=ANY(pg_blocking_pids(pid)))`,
			callback.Conn().PgConn().PID()).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		if blocked {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := callback.Exec(ctx, `SELECT id FROM team_member
		WHERE team_id=$1 AND user_id=$2 FOR NO KEY UPDATE NOWAIT`, testutil.North, julia); err != nil {
		t.Fatalf("signup holds membership while waiting for team: %v", err)
	}
	if err := callback.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-result; err != nil {
		t.Fatal(err)
	}
}

// An unrelated game must stay writable while a registration waits for the
// first game's row. Move kickoff past the writer's transaction start to catch
// stale snapshots of either the game settings or the clock.
func TestRosterConcurrencyAtStart(t *testing.T) {
	pool, svc := database(t)
	id, other := game(t, pool, 6), game(t, pool, 6)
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
		_, err := svc.Join(ctx, roster.JoinCommand{Command: command(id, julia)})
		result <- err
	}()
	for {
		var blocked bool
		if err := pool.QueryRow(ctx, `
			SELECT EXISTS (SELECT FROM pg_stat_activity WHERE $1=ANY(pg_blocking_pids(pid)))`,
			locker.Conn().PgConn().PID()).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		if blocked {
			break
		}
		select {
		case err := <-result:
			t.Fatalf("join did not wait for game row: %v", err)
		case <-time.After(10 * time.Millisecond):
		}
	}
	if _, err := svc.Join(ctx, roster.JoinCommand{Command: command(other, peter)}); err != nil {
		t.Fatalf("other game blocked: %v", err)
	}
	if _, err := locker.Exec(ctx, "UPDATE game SET starts_at=clock_timestamp() WHERE id=$1", id); err != nil {
		t.Fatal(err)
	}
	if err := locker.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-result; !errors.Is(err, roster.ErrClosed) {
		t.Fatalf("game started while waiting: %v", err)
	}
}
