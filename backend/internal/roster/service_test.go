package roster_test

import (
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/LedLimon/quizzy/backend/internal/identity"
	"github.com/LedLimon/quizzy/backend/internal/roster"
	"github.com/LedLimon/quizzy/backend/internal/teams"
	"github.com/LedLimon/quizzy/backend/internal/testutil"
)

const (
	julia = "00000000-0000-4000-8000-000000000007"
	peter = "00000000-0000-4000-8000-000000000008"
)

func member(t *testing.T, pool *pgxpool.Pool, teamID, userID string) string {
	t.Helper()
	var id string
	if err := pool.QueryRow(t.Context(), "SELECT id FROM team_member WHERE team_id=$1 AND user_id=$2",
		teamID, userID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func exec(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func TestRosterConcurrencyManual(t *testing.T) {
	pool, svc := database(t)
	ctx := t.Context()
	id := game(t, pool, 1)
	captain := member(t, pool, testutil.North, testutil.Dima)
	player := member(t, pool, testutil.North, julia)
	other := member(t, pool, testutil.Bridges, testutil.Eva)
	add := func(a roster.Addition) roster.JoinCommand {
		return roster.JoinCommand{Command: command(id, testutil.Dima), Add: &a}
	}
	guest := roster.Addition{GuestName: "Саша", InvitedBy: captain}
	for _, a := range []roster.Addition{{MemberID: other}, {GuestName: "Саша", InvitedBy: other}} {
		if _, err := svc.Join(ctx, add(a)); !errors.Is(err, teams.ErrNotFound) {
			t.Fatalf("cross-team addition: %v", err)
		}
	}
	unauthorized := add(guest)
	unauthorized.Caller = roster.Callback(julia)
	if _, err := svc.Join(ctx, unauthorized); !errors.Is(err, teams.ErrRoleRequired) {
		t.Fatalf("player adding guest: %v", err)
	}
	first := join(t, svc, roster.JoinCommand{Command: command(id, peter)})
	// An actual duplicate delivery must not create two guests. A different
	// request with the very same name and inviter must create a new entry.
	cmd := add(guest)
	var results [2]roster.RosterResult
	var errs [2]error
	var done sync.WaitGroup
	start := make(chan struct{})
	for i := range results {
		done.Go(func() {
			<-start
			results[i], errs[i] = svc.Join(ctx, cmd)
		})
	}
	close(start)
	done.Wait()
	if errs[0] != nil || errs[1] != nil || !reflect.DeepEqual(results[0], results[1]) {
		t.Fatalf("concurrent replay: %+v %v", results, errs)
	}
	a, b := results[0].Registration, join(t, svc, add(guest)).Registration
	known := join(t, svc, add(roster.Addition{MemberID: player}))
	self := join(t, svc, roster.JoinCommand{Command: command(id, julia)})
	if a.ID == b.ID || *a.Position != 1 || *b.Position != 2 || *known.Registration.Position != 3 ||
		self.Registration.ID != known.Registration.ID || self.RosterVersion != 4 {
		t.Fatalf("manual FIFO: %+v %+v %+v %+v", a, b, known, self)
	}
	cmd.Add = &roster.Addition{GuestName: "Другое имя"}
	if _, err := svc.Join(ctx, cmd); !errors.Is(err, identity.ErrConflict) {
		t.Fatalf("different body: %v", err)
	}

	remove := roster.LeaveCommand{Command: command(id, julia), RegistrationID: first.Registration.ID}
	if _, err := svc.Leave(ctx, remove); !errors.Is(err, teams.ErrNotFound) {
		t.Fatalf("removing someone else: %v", err)
	}
	remove.Command, remove.Reason = command(id, testutil.Dima), "BY_REQUEST"
	leave(t, svc, remove)
	var cycle, version, promoted int
	var reason, recipient string
	err := pool.QueryRow(ctx, `
		SELECT g.threshold_cycle, c.version, a.changes->>'reason', d.payload->>'memberId',
			(SELECT count(*) FROM registration WHERE game_id=g.id AND promoted_at IS NOT NULL)
		FROM game g JOIN captain_task c ON c.game_id=g.id AND c.status='OPEN' AND c.kind='BOOK_NOW'
			JOIN audit_log a ON a.entity_id=g.id AND action='REGISTRATION_LEFT'
			JOIN delivery_job d ON d.game_id=g.id AND d.kind='PROMOTED'
		WHERE g.id=$1 AND d.payload->>'registrationId'=$2`, id, a.ID).
		Scan(&cycle, &version, &reason, &recipient, &promoted)
	if err != nil || cycle != 1 || version != 1 || reason != remove.Reason || recipient != captain || promoted != 1 {
		t.Fatalf("replacement cycle=%d version=%d reason=%s recipient=%s promoted=%d err=%v",
			cycle, version, reason, recipient, promoted, err)
	}
}

func TestRosterRules(t *testing.T) {
	pool, svc := database(t)
	ctx := t.Context()
	t.Run("rollback on promotion delivery failure", func(t *testing.T) {
		id := game(t, pool, 1)
		first := join(t, svc, roster.JoinCommand{Command: command(id, julia)})
		waiting := join(t, svc, roster.JoinCommand{Command: command(id, peter)})
		cmd := roster.LeaveCommand{Command: command(id, julia), RegistrationID: first.Registration.ID}
		var revision int64
		if err := pool.QueryRow(ctx, "SELECT schedule_revision FROM team WHERE id=$1", testutil.North).Scan(&revision); err != nil {
			t.Fatal(err)
		}
		exec(t, pool, "ALTER TABLE delivery_job ADD CONSTRAINT fail_promotion CHECK (kind <> 'PROMOTED') NOT VALID")
		_, err := svc.Leave(ctx, cmd)
		exec(t, pool, "ALTER TABLE delivery_job DROP CONSTRAINT fail_promotion")
		var dbErr *pgconn.PgError
		if !errors.As(err, &dbErr) || dbErr.ConstraintName != "fail_promotion" {
			t.Fatalf("expected a failed enqueue: %v", err)
		}
		var before bool
		err = pool.QueryRow(ctx, `
			SELECT g.roster_version=2 AND t.schedule_revision=$5
				AND EXISTS (SELECT FROM registration WHERE id=$2 AND status='MAIN')
				AND EXISTS (SELECT FROM registration WHERE id=$3 AND status='WAITLIST')
				AND (SELECT count(*) FROM delivery_job WHERE game_id=$1 AND kind='REFRESH_PIN')=2
				AND (SELECT count(*) FROM delivery_job WHERE game_id=$1 AND kind='BOOK_NOW')=1
				AND NOT EXISTS (SELECT FROM delivery_job WHERE game_id=$1 AND kind='PROMOTED')
				AND (SELECT count(*) FROM audit_log WHERE entity_id=$1)=2
				AND NOT EXISTS (SELECT FROM command_result WHERE key=$4)
			FROM game g JOIN team t ON t.id=g.team_id WHERE g.id=$1`,
			id, first.Registration.ID, waiting.Registration.ID, cmd.Key, revision).Scan(&before)
		if err != nil || !before {
			t.Fatalf("partially committed exit: %v", err)
		}
		if got := leave(t, svc, cmd); got.RosterVersion != 3 || got.Roster.MainCount != 1 || got.Roster.WaitingCount != 0 {
			t.Fatalf("retry after rollback: %+v", got)
		}
	})

	t.Run("replay requires live session and permissions", func(t *testing.T) {
		id := game(t, pool, 1)
		sessions := identity.Sessions{Pool: pool, Teams: svc.Access, Now: time.Now, BotToken: testutil.BotToken}
		launch := testutil.SignedLaunch(`{"id":5000000003,"first_name":"Дима"}`, "", time.Now())
		session, err := sessions.Login(ctx, launch, uuid.NewString(), "/api/v1/auth/telegram")
		if err != nil {
			t.Fatal(err)
		}
		actor, err := sessions.Authenticate(ctx, session.Token)
		if err != nil {
			t.Fatal(err)
		}
		cmd := roster.JoinCommand{Command: command(id, testutil.Dima)}
		cmd.Caller = roster.Session(actor)
		first := join(t, svc, cmd)
		if got := join(t, svc, roster.JoinCommand{Command: command(id, testutil.Dima)}); got.Registration.ID != first.Registration.ID {
			t.Fatal("callback failed to find Mini App registration")
		}
		if err := sessions.Logout(ctx, session.Token, uuid.NewString(), "/api/v1/auth/logout"); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.Join(ctx, cmd); !errors.Is(err, identity.ErrExpired) {
			t.Fatalf("replayed after logout: %v", err)
		}
		exec(t, pool, "UPDATE game SET captain_id=$2 WHERE id=$1", id, member(t, pool, testutil.North, julia))
		manual := roster.JoinCommand{Command: command(id, julia), Add: &roster.Addition{GuestName: "Саша"}}
		join(t, svc, manual)
		exec(t, pool, "UPDATE game SET captain_id=NULL WHERE id=$1", id)
		if _, err := svc.Join(ctx, manual); !errors.Is(err, teams.ErrRoleRequired) {
			t.Fatalf("replayed after reassignment: %v", err)
		}
	})

	t.Run("database invariants", func(t *testing.T) {
		id := game(t, pool, 1)
		join(t, svc, roster.JoinCommand{Command: command(id, julia)})
		local := member(t, pool, testutil.North, julia)
		other := member(t, pool, testutil.Bridges, testutil.Eva)
		for _, bad := range []struct {
			member, guest any
			seq           int
			code          string
		}{
			{local, nil, 2, "23505"},
			{nil, "Гость", 1, "23505"},
			{nil, "  ", 2, "23514"},
			{local, "Гость", 2, "23514"},
			{other, nil, 2, "23503"},
		} {
			_, err := pool.Exec(ctx, `
				INSERT INTO registration(team_id,game_id,member_id,guest_name,added_by,status,queue_seq)
				VALUES($1,$2,$3,$4,$5,'WAITLIST',$6)`, testutil.North, id, bad.member, bad.guest, local, bad.seq)
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != bad.code {
				t.Fatalf("expected %s, got %v", bad.code, err)
			}
		}
	})

	t.Run("partial confirmation, conflict, refusal and reopening", func(t *testing.T) {
		id := game(t, pool, 3)
		self := func(user string) roster.JoinCommand { return roster.JoinCommand{Command: command(id, user)} }
		first := join(t, svc, self(testutil.Dima))
		second := join(t, svc, self(julia))
		exec(t, pool, "UPDATE game SET booking_status='CONFIRMED', confirmed_seats=1 WHERE id=$1", id)
		if _, err := svc.Join(ctx, self(peter)); !errors.Is(err, roster.ErrClosed) {
			t.Fatalf("overbooked game: %v", err)
		}
		leave(t, svc, roster.LeaveCommand{Command: command(id, julia), RegistrationID: second.Registration.ID})
		queued := join(t, svc, self(peter))
		if queued.Roster.Capacity != 1 || queued.Registration.Status != "WAITLIST" {
			t.Fatalf("confirmed limit: %+v", queued)
		}
		exec(t, pool, "UPDATE game SET booking_status='DECLINED', confirmed_seats=NULL WHERE id=$1", id)
		got := leave(t, svc, roster.LeaveCommand{Command: command(id, testutil.Dima), RegistrationID: first.Registration.ID})
		if got.Roster.MainCount != 0 || got.Roster.WaitingCount != 1 {
			t.Fatalf("promoted during refusal: %+v", got)
		}
		if _, err := svc.Join(ctx, self(julia)); !errors.Is(err, roster.ErrClosed) {
			t.Fatalf("joined during refusal: %v", err)
		}
		exec(t, pool, "UPDATE game SET booking_status='CONFIRMED', confirmed_seats=1 WHERE id=$1", id)
		newcomer := join(t, svc, self(julia))
		if newcomer.Registration.Status != "WAITLIST" || join(t, svc, self(peter)).Registration.Status != "MAIN" {
			t.Fatalf("bypassed queue on reopening: %+v", newcomer)
		}
	})

	t.Run("full, retry after vacancy, threshold cycles", func(t *testing.T) {
		id := game(t, pool, 1)
		_, err := svc.ChangeLimits(ctx, roster.LimitsCommand{Command: command(id, testutil.Dima),
			ExpectedVersion: 1, Capacity: 1, WaitlistEnabled: false})
		if err != nil {
			t.Fatal(err)
		}
		first := join(t, svc, roster.JoinCommand{Command: command(id, julia)})
		retry := roster.JoinCommand{Command: command(id, peter)}
		for i := range 2 {
			if _, err := svc.Join(ctx, retry); !errors.Is(err, roster.ErrFull) {
				t.Fatalf("expected GAME_FULL: %v", err)
			}
			if i == 0 {
				leave(t, svc, roster.LeaveCommand{Command: command(id, julia), RegistrationID: first.Registration.ID})
			}
		}
		join(t, svc, roster.JoinCommand{Command: command(id, peter)})
		var total, open int
		err = pool.QueryRow(ctx, `
			SELECT count(*), count(*) FILTER (WHERE status='OPEN') FROM captain_task
			WHERE game_id=$1 AND kind='BOOK_NOW'`, id).Scan(&total, &open)
		if err != nil || total != 2 || open != 1 {
			t.Fatalf("tasks=%d open=%d err=%v", total, open, err)
		}
	})

	t.Run("closed and frozen games", func(t *testing.T) {
		for _, change := range []string{
			"status='DRAFT'", "status='PUBLISHED', starts_at=now()",
			"starts_at=now()+interval '1 day', roster_frozen_at=now(), roster_snapshot='{}'",
			"status='CANCELLED', archived_at=now(), roster_frozen_at=now(), roster_snapshot='{}'",
			"status='FINISHED', archived_at=now(), roster_frozen_at=now(), roster_snapshot='{}'",
		} {
			// Archived games cannot be rewritten to set up the next case.
			id := game(t, pool, 1)
			first := join(t, svc, roster.JoinCommand{Command: command(id, julia)})
			exec(t, pool, "UPDATE game SET "+change+" WHERE id=$1", id)
			_, err := svc.Join(ctx, roster.JoinCommand{Command: command(id, peter)})
			_, leaveErr := svc.Leave(ctx, roster.LeaveCommand{Command: command(id, julia), RegistrationID: first.Registration.ID})
			_, limitErr := svc.ChangeLimits(ctx, roster.LimitsCommand{Command: command(id, testutil.Dima), ExpectedVersion: 1, Capacity: 2, WaitlistEnabled: true})
			if !errors.Is(err, roster.ErrClosed) || !errors.Is(leaveErr, roster.ErrClosed) || !errors.Is(limitErr, roster.ErrClosed) {
				t.Fatalf("%s: join=%v leave=%v change=%v", change, err, leaveErr, limitErr)
			}
		}
	})
}
