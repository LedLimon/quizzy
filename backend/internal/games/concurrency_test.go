package games_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/LedLimon/quizzy/backend/internal/roster"
	"github.com/LedLimon/quizzy/backend/internal/teams"
	"github.com/LedLimon/quizzy/backend/internal/testutil"
)

func TestEditAndReadDuringRosterChange(t *testing.T) {
	s := setupGames(t)
	id := createGame(t, s, command(draftBody)).Game.ID
	other := createGame(t, s, command(draftBody)).Game.ID
	publish(t, s, confirm(preview(t, s, id, other), id, other))
	// Roster uses the database clock, while session and publication use the test clock.
	start := time.Now().UTC().Truncate(time.Second).Add(24 * time.Hour)
	if !start.After(now) {
		start = now.Add(time.Hour)
	}
	execGameSQL(t, s, "UPDATE game SET starts_at=$1", start)
	// Stop a real Join or Leave while it holds the game and is about to update
	// the team revision. The second game never touches this advisory lock.
	execGameSQL(t, s, `CREATE FUNCTION hold_registration() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN PERFORM pg_advisory_xact_lock(55); RETURN NEW; END $$;
		CREATE TRIGGER hold_registration AFTER INSERT OR UPDATE ON registration
			FOR EACH ROW WHEN (NEW.game_id='`+id+`') EXECUTE FUNCTION hold_registration()`)
	svc := roster.Service{DB: s.Pool, Access: s.Access}
	change := func(ctx context.Context, game, registration string) (string, error) {
		user := julia
		if game == other {
			user = peter
		}
		cmd := roster.Command{TeamID: testutil.North, GameID: game, Caller: roster.Callback(user), Key: uuid.NewString()}
		if registration != "" {
			_, err := svc.Leave(ctx, roster.LeaveCommand{Command: cmd, RegistrationID: registration})
			return "", err
		}
		got, err := svc.Join(ctx, roster.JoinCommand{Command: cmd})
		if err != nil {
			return "", err
		}
		return got.Registration.ID, nil
	}
	var current, unrelated string
	for phase, name := range []string{"join", "leave"} {
		if !t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
			defer cancel()
			gate, err := s.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer gate.Rollback(t.Context())
			if _, err := gate.Exec(ctx, "SELECT pg_advisory_xact_lock(55)"); err != nil {
				t.Fatal(err)
			}
			waitForBlock := func(pid int32) int32 {
				t.Helper()
				for {
					var blocked int32
					if err := s.Pool.QueryRow(ctx, `SELECT coalesce(max(pid),0) FROM pg_stat_activity
						WHERE $1=ANY(pg_blocking_pids(pid))`, pid).Scan(&blocked); err != nil {
						t.Fatalf("waiting for blocker %d: %v", pid, err)
					}
					if blocked != 0 {
						return blocked
					}
					time.Sleep(10 * time.Millisecond)
				}
			}
			changed := make(chan error, 1)
			go func() {
				var err error
				current, err = change(ctx, id, current)
				changed <- err
			}()
			writer := waitForBlock(int32(gate.Conn().PgConn().PID()))
			edited := make(chan error, 1)
			cmd := command(fmt.Sprintf(`{"expectedVersion":%d,"confirmedStartsAt":%q,"fields":{"note":%q}}`,
				phase+2, start.Format(time.RFC3339), name))
			go func() {
				_, err := s.EditGame(ctx, testutil.North, id, s.dima, cmd)
				edited <- err
			}()
			waitForBlock(writer)
			items, err := s.ListManagedGames(ctx, testutil.North, s.dima, nil, nil)
			if err != nil || len(items) != 2 {
				t.Fatalf("listing while editing: %v", err)
			}
			for _, g := range items {
				if g.Roster.MainCount != phase || g.RosterVersion != int64(phase) {
					t.Fatalf("mixed snapshots: %+v", g)
				}
			}
			before, err := s.GetManagedGame(ctx, testutil.North, id, s.dima)
			if err != nil || len(before.Lineup.Main) != phase || before.Game.RosterVersion != int64(phase) {
				t.Fatalf("reading game while editing: %+v %v", before, err)
			}
			manager := teams.Manager{Access: s.Access, UserID: s.dima.UserID,
				CheckSession: func(ctx context.Context, tx pgx.Tx) error { return s.dima.RequireActive(ctx, tx, s.Access.Now) }}
			readCtx, stop := context.WithTimeout(ctx, 3*time.Second)
			members, err := manager.Members(readCtx, testutil.North, id)
			stop()
			if err != nil || len(members) == 0 {
				t.Fatalf("opening the editor blocked on roster writers: %v", err)
			}
			unrelated, err = change(ctx, other, unrelated)
			if err != nil {
				t.Fatalf("other game blocked: %v", err)
			}
			if err := gate.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if rosterErr, editErr := <-changed, <-edited; rosterErr != nil || editErr != nil {
				t.Fatalf("roster=%v edit=%v", rosterErr, editErr)
			}
			detail, err := s.EditGame(ctx, testutil.North, id, s.dima, cmd)
			if err != nil || detail.Game.Note == nil || *detail.Game.Note != name ||
				detail.Game.Version != int64(phase+3) || detail.Game.RosterVersion != int64(phase+1) ||
				detail.Game.Roster.MainCount != 1-phase {
				t.Fatalf("lost edit or roster: %+v %v", detail, err)
			}
			jobs := 1 + 3*(phase+1)
			checkPublication(t, s, 2, jobs, jobs)
		}) {
			return
		}
	}
}

type membershipChecks int

func (n *membershipChecks) IsMember(context.Context, int64, int64) (bool, error) {
	*n++
	return true, nil
}

func TestEditRetriesWholeTransaction(t *testing.T) {
	s := setupGames(t)
	id := createGame(t, s, command(draftBody)).Game.ID
	publish(t, s, confirm(preview(t, s, id), id))
	// Fail after queuing the refresh. A sequence survives transaction rollback.
	execGameSQL(t, s, `CREATE SEQUENCE attempts;
		CREATE FUNCTION fail_edit() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			CASE nextval('attempts')
				WHEN 1 THEN RAISE SQLSTATE '40P01';
				WHEN 3 THEN RETURN NEW;
				ELSE RAISE SQLSTATE '40001';
			END CASE;
		END $$;
		CREATE TRIGGER fail_edit AFTER INSERT ON audit_log
			FOR EACH ROW WHEN (NEW.action='GAME_EDITED') EXECUTE FUNCTION fail_edit()`)
	var checks membershipChecks
	s.Access.Members = &checks
	ctx := t.Context()
	cmd := command(`{"expectedVersion":2,"confirmedStartsAt":"2027-01-01T00:30:00+03:00","fields":{"note":"После повтора"}}`)
	got, err := s.EditGame(ctx, testutil.North, id, s.dima, cmd)
	if err != nil || got.Game.Version != 3 || checks != 3 {
		t.Fatalf("retry version=%d access checks=%d: %v", got.Game.Version, checks, err)
	}
	if _, err := s.EditGame(ctx, testutil.North, id, s.dima, cmd); err != nil {
		t.Fatalf("replay with original key: %v", err)
	}
	checks = 0
	next := command(`{"expectedVersion":3,"confirmedStartsAt":"2027-01-01T00:30:00+03:00","fields":{"note":null}}`)
	_, err = s.EditGame(ctx, testutil.North, id, s.dima, next)
	var dbErr *pgconn.PgError
	if !errors.As(err, &dbErr) || dbErr.Code != "40001" || checks != 3 {
		t.Fatalf("retry limit: %d attempts, %v", checks, err)
	}
	checkPublication(t, s, 1, 2, 2)
}
