package teams_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/LedLimon/quizzy/backend/internal/teams"
	"github.com/LedLimon/quizzy/backend/internal/testutil"
)

func (f fixture) snapshot(t *testing.T, chatID int64) teams.ParticipantImport {
	t.Helper()
	p := teams.ParticipantImport{ChatID: chatID, Started: f.sessions.Now()}
	err := f.pool.QueryRow(t.Context(), `INSERT INTO telegram_participant_import(team_id,bot_id,chat_id,origin)
		SELECT id,42,chat_id,coalesce(migrated_from_chat_id,0) FROM team WHERE chat_id=$1
		ON CONFLICT (team_id) DO UPDATE SET chat_id=excluded.chat_id, origin=excluded.origin, request_id=gen_random_uuid()
		RETURNING team_id,request_id,origin`, chatID).Scan(&p.TeamID, &p.RequestID, &p.Origin)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func (f fixture) checkActive(t *testing.T, id int64, want string) {
	t.Helper()
	got := f.scalar(t, `SELECT count(*)::text FROM team_member m JOIN app_user u ON u.id=m.user_id
		WHERE m.team_id=$1 AND u.telegram_user_id=$2 AND m.active`, testutil.North, id)
	if got != want {
		t.Errorf("user %d active in North: got %s, want %s", id, got, want)
	}
}

func TestSnapshotDepartureOrder(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	p := f.snapshot(t, northChat)
	page := func(id int64) {
		t.Helper()
		if err := p.Save(ctx, f.pool, []teams.Participant{{ID: id, Name: "Имя"}}); err != nil {
			t.Fatal(err)
		}
	}
	leave := func(id int64) {
		f.apply(t, func(ctx context.Context, tx pgx.Tx) error {
			return teams.MembershipChange(ctx, tx, northChat, id, p.Started.Unix()-10, id, false)
		})
	}
	// A stale listing is not a newer live membership check. Delivery
	// order of the very first page and a delayed leave must not matter.
	leave(71)
	page(71)
	page(72)
	leave(72)
	f.checkActive(t, 71, "0")
	f.checkActive(t, 72, "0")

	access := f.sessions.Teams
	access.Members = absent{}
	for _, id := range []int64{73, 74} {
		negative, err := access.CheckLink(ctx, "north", id)
		if err != nil {
			t.Fatal(err)
		}
		if id == 73 {
			page(id)
		}
		f.apply(t, func(ctx context.Context, tx pgx.Tx) error {
			_, err := negative.Apply(ctx, tx)
			return err
		})
		page(id)
		f.checkActive(t, id, "0")
	}

	// Start a login before the first membership exists. Even a delayed
	// departure must invalidate the outstanding positive response.
	f.exec(t, "INSERT INTO app_user(telegram_user_id,name) VALUES (75,'Имя')")
	login := func() teams.Link {
		link, err := f.sessions.Teams.CheckLink(ctx, "north", 75)
		if err != nil {
			t.Fatal(err)
		}
		return link
	}
	apply := func(link teams.Link) {
		f.apply(t, func(ctx context.Context, tx pgx.Tx) error {
			_, err := link.Apply(ctx, tx)
			return err
		})
	}
	stale := login()
	leave(75)
	apply(stale)
	f.checkActive(t, 75, "0")
	apply(login())
	f.checkActive(t, 75, "1")

	// A fresh join can create a version-one row, just like a snapshot.
	// An old callback must not consume this new period of membership.
	callback, err := teams.PrepareCallback(ctx, f.pool, northChat, 76)
	if err != nil {
		t.Fatal(err)
	}
	leave(76)
	f.apply(t, func(ctx context.Context, tx pgx.Tx) error {
		return teams.MemberJoined(ctx, tx, northChat, p.Started.Unix(), 80, teams.Participant{ID: 76, Name: "Имя"})
	})
	f.apply(t, func(ctx context.Context, tx pgx.Tx) error {
		_, _, err := callback.Apply(ctx, tx, testutil.North, true, "Имя")
		if !errors.Is(err, teams.ErrNotFound) {
			t.Errorf("pre-departure callback: %v", err)
		}
		return nil
	})
	f.checkActive(t, 76, "1")
}

func TestSnapshotMigrationDepartures(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	const dst = -1000000000077
	old := f.snapshot(t, northChat)
	leave := func(chat, id int64) {
		f.apply(t, func(ctx context.Context, tx pgx.Tx) error {
			return teams.MembershipChange(ctx, tx, chat, id, old.Started.Add(time.Second).Unix(), id, false)
		})
	}
	leave(dst, 81) // before the migration message and before the first page
	leave(dst, 82)
	leave(northChat, 83)
	if err := old.Save(ctx, f.pool, []teams.Participant{{ID: 81, Name: "Имя"}}); err != nil {
		t.Fatal(err)
	}
	migrate := func(ctx context.Context, tx pgx.Tx) error { return teams.MigrateChat(ctx, tx, northChat, dst) }
	f.apply(t, migrate)
	f.checkActive(t, 81, "0")
	leave(northChat, 84) // delayed event from the retired alias
	p := f.snapshot(t, dst)
	if err := p.Save(ctx, f.pool, []teams.Participant{{ID: 82, Name: "Имя"}, {ID: 83, Name: "Имя"}, {ID: 84, Name: "Имя"}}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{82, 83, 84} {
		f.checkActive(t, id, "0")
	}
	f.apply(t, func(ctx context.Context, tx pgx.Tx) error {
		return teams.MemberJoined(ctx, tx, dst, p.Started.Unix()+2, 85, teams.Participant{ID: 84, Name: "Снова в чате"})
	})
	f.apply(t, migrate)
	f.checkActive(t, 84, "1")
}
