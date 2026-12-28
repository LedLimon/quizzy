package teams_test

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/LedLimon/quizzy/backend/internal/roster"
	"github.com/LedLimon/quizzy/backend/internal/testutil"
)

// Stop Join after it has locked the member, before it advances the team's
// schedule revision. A role writer waiting for the same member must leave
// that revision writable. A retry alone would hide the original deadlock.
func TestRoleChangeDuringJoin(t *testing.T) {
	f := setup(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	id := uuid.NewString()
	f.exec(t, `INSERT INTO game(id,team_id,title,starts_at,time_zone,details,min_to_book,capacity,waitlist_enabled,reminders,status)
		SELECT $1,id,'Игра',clock_timestamp()+interval '1 day',time_zone,'{}',2,6,true,'{}','PUBLISHED'
		FROM team WHERE id=$2`, id, testutil.North)
	f.exec(t, `CREATE FUNCTION hold_join() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN PERFORM pg_advisory_xact_lock(61); RETURN NEW; END $$;
		CREATE TRIGGER hold_join AFTER INSERT ON registration FOR EACH ROW EXECUTE FUNCTION hold_join()`)
	gate, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Rollback(t.Context())
	if _, err := gate.Exec(ctx, "SELECT pg_advisory_xact_lock(61)"); err != nil {
		t.Fatal(err)
	}
	wait := func(pid int32) int32 {
		t.Helper()
		for {
			var blocked int32
			if err := f.pool.QueryRow(ctx, `SELECT coalesce(max(pid),0) FROM pg_stat_activity
				WHERE $1=ANY(pg_blocking_pids(pid))`, pid).Scan(&blocked); err != nil {
				t.Fatal(err)
			}
			if blocked != 0 {
				return blocked
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	svc := roster.Service{DB: f.pool, Access: f.sessions.Teams}
	join := make(chan error, 1)
	go func() {
		_, err := svc.Join(ctx, roster.JoinCommand{Command: roster.Command{
			TeamID: testutil.North, GameID: id, Caller: roster.Callback(testutil.Dima), Key: uuid.NewString(),
		}})
		join <- err
	}()
	writer := wait(int32(gate.Conn().PgConn().PID()))
	role := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		role <- f.admin.request("PATCH", north+"members/"+northDima, uuid.NewString(), `{"role":"PLAYER","expectedVersion":1}`)
	}()
	wait(writer)
	// Probe the exact lock Join needs while the role change waits. NOWAIT
	// detects an inversion even if PostgreSQL would choose Join as victim.
	_, probeErr := f.pool.Exec(ctx, "SELECT id FROM team WHERE id=$1 FOR NO KEY UPDATE NOWAIT", testutil.North)
	if err := gate.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	response, err := <-role, <-join
	if err != nil || probeErr != nil || response.Code != 200 {
		t.Fatalf("join=%v, revision lock=%v, role=%d %s", err, probeErr, response.Code, response.Body)
	}
	got := f.scalar(t, `SELECT m.role || ':' || t.schedule_revision::text || ':' ||
		(SELECT count(*) FROM registration r WHERE r.game_id=$2 AND r.member_id=m.id AND r.status='MAIN')::text
		FROM team_member m JOIN team t ON t.id=m.team_id WHERE m.id=$1`, northDima, id)
	if got != "PLAYER:1:1" {
		t.Fatalf("role, revision and registration: %s", got)
	}
}

func TestRoleChangeRetries(t *testing.T) {
	f := setup(t)
	// SQLSTATEs raised after the role update must retry the whole transaction.
	// Unlike audit and role rows the sequence is not rolled back.
	f.exec(t, `CREATE SEQUENCE role_attempts;
		CREATE FUNCTION fail_role_audit() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			CASE nextval('role_attempts')
				WHEN 1 THEN RAISE SQLSTATE '40P01';
				WHEN 2 THEN RAISE SQLSTATE '40001';
				ELSE RETURN NEW;
			END CASE;
		END $$;
		CREATE TRIGGER fail_role_audit AFTER INSERT ON audit_log
			FOR EACH ROW WHEN (NEW.action='ROLE_CHANGED') EXECUTE FUNCTION fail_role_audit()`)
	key := uuid.NewString()
	for range 2 {
		res := f.admin.request("PATCH", north+"members/"+northDima, key, `{"role":"PLAYER","expectedVersion":1}`)
		checkResponse(t, res, 200, "")
	}
	got := f.scalar(t, `SELECT role || ':' || version::text || ':' ||
		(SELECT count(*) FROM audit_log WHERE entity_id=$1 AND action='ROLE_CHANGED')::text ||
		':' || (SELECT last_value FROM role_attempts)::text FROM team_member WHERE id=$1`, northDima)
	if got != "PLAYER:2:1:3" {
		t.Fatalf("role, version, audits and attempts: %s", got)
	}
	// A genuine database failure must remain distinguishable from Telegram.
	f.exec(t, "ALTER TABLE team_member RENAME COLUMN display_name TO unavailable_name")
	res := f.admin.request("PATCH", north+"members/"+northDima, uuid.NewString(),
		`{"role":"CAPTAIN","expectedVersion":2}`)
	checkResponse(t, res, 500, "INTERNAL_ERROR")
}
