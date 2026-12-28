package teams

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/LedLimon/quizzy/backend/internal/storage"
	"github.com/LedLimon/quizzy/backend/internal/testutil"
)

type checkFunc func(context.Context, int64, int64) (bool, error)

func (f checkFunc) IsMember(ctx context.Context, chatID, userID int64) (bool, error) {
	return f(ctx, chatID, userID)
}

func TestTeamAccess(t *testing.T) {
	ctx := t.Context()
	pool, err := storage.Open(ctx, testutil.Postgres(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err = storage.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	testutil.TwoTeams(t, pool)
	const north, bridges, dima, eva = testutil.North, testutil.Bridges, testutil.Dima, testutil.Eva
	now := time.Date(2026, 1, 5, 12, 0, 0, 0, time.UTC)
	var unavailable, left bool
	var calls int
	a := Access{Pool: pool, Now: func() time.Time { return now }, Members: checkFunc(func(_ context.Context, chat, user int64) (bool, error) {
		calls++
		if user != testutil.DimaTelegram && user != 5000000004 || chat != -1000000000001 && chat != -1000000000002 {
			t.Fatal("wrong Telegram identifiers")
		}
		if chat == -1000000000001 {
			if user != testutil.DimaTelegram {
				t.Fatal("foreign ID reached membership adapter")
			}
			if unavailable {
				return false, errors.New("private Telegram data")
			}
			return !left, nil
		}
		return true, nil
	})}
	check := func(team, user string, action Action, want error) Membership {
		t.Helper()
		m, err := a.RequireAccess(ctx, team, user, action)
		if err != want || err != nil && m != (Membership{}) {
			t.Fatalf("action %d: got %v, want %v or leaked membership", action, err, want)
		}
		return m
	}
	t.Run("one user, two roles", func(t *testing.T) {
		n := check(north, dima, ManageTeam, nil)
		b := check(bridges, dima, Participate, nil)
		if n.Role != "CAPTAIN" || !n.CanManageTeam || n.CanChangeRoles || b.Role != "PLAYER" || b.CanManageTeam || b.MemberID == n.MemberID {
			t.Fatal("permissions crossed team boundaries")
		}
		check(bridges, dima, ManageTeam, ErrRoleRequired)
		check(north, dima, ChangeRoles, ErrRoleRequired)
		check(bridges, eva, Disconnect, nil)
		check(bridges, eva, EditResult, ErrRoleRequired)
		check(bridges, eva, Action(999), ErrRoleRequired)
	})
	t.Run("foreign team indistinguishable from absent", func(t *testing.T) {
		before := calls
		for _, id := range []string{north, uuid.NewString(), "bad-id"} {
			check(id, eva, Participate, ErrNotFound)
		}
		if calls != before {
			t.Fatal("probed a foreign chat")
		}
	})
	t.Run("only the assigned game, until transfer", func(t *testing.T) {
		a2, b1, b2 := uuid.NewString(), uuid.NewString(), uuid.NewString()
		player := check(bridges, dima, Participate, nil)
		admin := check(bridges, eva, ChangeRoles, nil)
		captainID := player.MemberID
		lookup := func(_ context.Context, team, id string) (string, error) {
			switch {
			case team == north && id == a2, team == bridges && id == b2:
				return "", nil
			case team == bridges && id == b1:
				return captainID, nil
			default:
				return "", ErrNotFound
			}
		}
		game := func(team, id, user string, action Action, want error) {
			t.Helper()
			m, err := a.RequireGameAccess(ctx, team, id, user, action, lookup)
			if err != want || err != nil && m != (Membership{}) {
				t.Fatalf("got %v, want %v or leaked game membership", err, want)
			}
		}
		game(north, b1, dima, ManageGame, ErrNotFound)
		game(north, a2, dima, EditResult, nil)
		game(bridges, b1, dima, EditResult, nil)
		game(bridges, b1, dima, ManageTeam, ErrRoleRequired)
		game(bridges, b2, dima, ManageGame, ErrRoleRequired)
		game(bridges, b1, eva, ManageGame, nil)
		game(bridges, b1, eva, EditResult, ErrRoleRequired)
		captainID = admin.MemberID
		game(bridges, b1, dima, ManageGame, ErrRoleRequired)
		game(bridges, b1, eva, EditResult, nil)
	})
	t.Run("temporary failure preserves membership, departure revokes it", func(t *testing.T) {
		unavailable = true
		check(north, dima, Participate, ErrUnavailable)
		if list, err := a.ForUser(ctx, dima); err != ErrUnavailable || list != nil {
			t.Fatal("partial profile on failure")
		}
		unavailable = false
		check(north, dima, ManageTeam, nil)
		left = true
		check(north, dima, ManageTeam, ErrNotFound)
		left = false
		check(north, dima, Participate, ErrNotFound)
		check(bridges, dima, Participate, nil)
	})
}
