package roster_test

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/LedLimon/quizzy/backend/internal/identity"
	"github.com/LedLimon/quizzy/backend/internal/roster"
	"github.com/LedLimon/quizzy/backend/internal/testutil"
)

func TestRosterLeaveExpectations(t *testing.T) {
	pool, svc := database(t)
	ctx := t.Context()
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
	id := game(t, pool, 1)
	first := join(t, svc, roster.JoinCommand{Command: command(id, julia)})
	queued := join(t, svc, roster.JoinCommand{Command: command(id, testutil.Dima)})
	cmd := roster.LeaveCommand{Command: command(id, testutil.Dima), RegistrationID: queued.Registration.ID}
	cmd.Caller = roster.Session(actor)
	reject := func(cmd roster.LeaveCommand, want error) {
		t.Helper()
		if _, err := svc.Leave(ctx, cmd); !errors.Is(err, want) {
			t.Fatalf("leave expecting %q (warn=%t): got %v, want %v",
				cmd.ExpectedStatus, cmd.ExpectedWarnBeforeLeave, err, want)
		}
	}
	reject(cmd, roster.ErrInvalid)
	cmd.ExpectedStatus = "LEFT"
	reject(cmd, roster.ErrInvalid)
	cmd.ExpectedStatus = "WAITLIST"

	// Promotion changes the status but neither the registration ID nor the warning.
	leave(t, svc, roster.LeaveCommand{Command: command(id, julia), RegistrationID: first.Registration.ID, ExpectedStatus: "MAIN"})
	reject(cmd, roster.ErrStale)
	reject(cmd, roster.ErrStale)
	cmd.ExpectedStatus = "MAIN"
	reject(cmd, identity.ErrConflict)

	// Booking can change without a new roster version.
	cmd.Key = uuid.NewString()
	exec(t, pool, "UPDATE game SET booking_status='CONFIRMED', confirmed_seats=1 WHERE id=$1", id)
	reject(cmd, roster.ErrStale)
	cmd.ExpectedWarnBeforeLeave = true
	reject(cmd, identity.ErrConflict)
	cmd.Key = uuid.NewString()
	left := leave(t, svc, cmd)
	if left.RosterVersion != 4 || left.Roster.MainCount != 0 || left.Registration.ID != cmd.RegistrationID {
		t.Fatalf("confirmed leave: %+v", left)
	}

	// A lost response must replay the old outcome without touching a later signup.
	rejoined := join(t, svc, roster.JoinCommand{Command: command(id, testutil.Dima)})
	if got := leave(t, svc, cmd); !reflect.DeepEqual(got, left) {
		t.Fatalf("lost response: %+v", got)
	}
	replacement := cmd
	replacement.RegistrationID = rejoined.Registration.ID
	reject(replacement, identity.ErrConflict)
	cmd.Key = uuid.NewString()
	reject(cmd, roster.ErrStale)
	current := join(t, svc, roster.JoinCommand{Command: command(id, testutil.Dima)})
	if current.Registration.ID != replacement.RegistrationID || current.RosterVersion != 5 {
		t.Fatalf("replacement was removed: %+v", current)
	}
}
