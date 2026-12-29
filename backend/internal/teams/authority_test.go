package teams_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/LedLimon/quizzy/backend/internal/api"
	"github.com/LedLimon/quizzy/backend/internal/games"
	"github.com/LedLimon/quizzy/backend/internal/roster"
	"github.com/LedLimon/quizzy/backend/internal/teams"
	"github.com/LedLimon/quizzy/backend/internal/telegram"
	"github.com/LedLimon/quizzy/backend/internal/testutil"
)

func (f fixture) transition(t *testing.T, at, update int64, joined bool) {
	t.Helper()
	f.apply(t, func(ctx context.Context, tx pgx.Tx) error {
		return teams.MembershipChange(ctx, tx, northChat, testutil.DimaTelegram, at, update, joined)
	})
}

func (f fixture) returnToNorth(t *testing.T) {
	t.Helper()
	link, err := f.sessions.Teams.CheckLink(t.Context(), "north", testutil.DimaTelegram)
	if err != nil {
		t.Fatal(err)
	}
	f.apply(t, func(ctx context.Context, tx pgx.Tx) error {
		id, err := link.Apply(ctx, tx)
		if err == nil && (id == nil || *id != testutil.North) {
			t.Fatal("fresh login did not restore membership")
		}
		return err
	})
}

func (f fixture) promote(t *testing.T) {
	t.Helper()
	version := f.scalar(t, "SELECT version::text FROM team_member WHERE id=$1", northDima)
	f.admin.call(t, "PATCH", north+"members/"+northDima, `{"role":"ADMIN","expectedVersion":`+version+`}`, 200, "")
}

func TestMembershipBeforeMigration(t *testing.T) {
	f := setup(t)
	f.promote(t)
	const dst int64 = -23456
	at := f.sessions.Now().Unix() + 10
	for i, joined := range []bool{false, true} {
		f.apply(t, func(ctx context.Context, tx pgx.Tx) error {
			return teams.MembershipChange(ctx, tx, dst, testutil.DimaTelegram, at, int64(21+i), joined)
		})
	}
	f.apply(t, func(ctx context.Context, tx pgx.Tx) error {
		return teams.BotPermissions(ctx, tx, dst, at, 23, false, false)
	})
	f.apply(t, func(ctx context.Context, tx pgx.Tx) error {
		return teams.BotPermissions(ctx, tx, dst, at-1, 20, true, true)
	})
	f.apply(t, func(ctx context.Context, tx pgx.Tx) error {
		return teams.MigrateChat(ctx, tx, northChat, dst)
	})
	if got := f.scalar(t, "SELECT role FROM team_member WHERE id=$1", northDima); got != "PLAYER" {
		t.Fatalf("pre-migration return preserved %s", got)
	}
	if got := f.scalar(t, "SELECT role||':'||active::text FROM team_member WHERE id=$1", bridgesDima); got != "PLAYER:true" {
		t.Fatalf("membership in a different team changed: %s", got)
	}
	if got := f.scalar(t, "SELECT (bot_can_deliver OR bot_can_send)::text FROM team WHERE id=$1", testutil.North); got != "false" {
		t.Fatal("bot removed before migration still allowed to send")
	}
	if got := f.scalar(t, "SELECT count(*)::text FROM telegram_unbound_event WHERE chat_id=$1", dst); got != "0" {
		t.Fatalf("retained early events: %s", got)
	}
}

func TestRecoveryRechecksCandidate(t *testing.T) {
	f := setup(t)
	adminID := f.scalar(t, "SELECT id FROM team_member WHERE team_id=$1 AND role='ADMIN'", testutil.North)
	ctx := t.Context()
	at := f.sessions.Now().Unix()
	b := &bot{status: map[string]string{"5000000003": "administrator", "5000000005": "left", "1": "creator"}}
	c := teams.Connector{Pool: f.pool, Now: f.sessions.Now,
		Telegram: telegram.Client{BotID: 42, Membership: telegram.Membership{Token: "fake", Transport: b}}}
	check := func(actor int64, change func()) {
		t.Helper()
		plan, err := c.PrepareSetup(ctx, northChat, actor)
		if err != nil {
			t.Fatal(err)
		}
		change()
		err = pgx.BeginFunc(ctx, f.pool, func(tx pgx.Tx) error {
			_, err := plan.Apply(ctx, tx)
			return err
		})
		if !errors.Is(err, teams.ErrUnavailable) {
			t.Fatalf("expected a fresh Telegram check, got %v", err)
		}
	}
	check(testutil.DimaTelegram, func() {
		f.transition(t, at, 10, false)
		f.returnToNorth(t)
	})
	f.checkMember(t, northDima, "PLAYER:true")
	// A rejected grant must not roll back a separately confirmed absence.
	f.checkMember(t, adminID, "PLAYER:false")
	link, err := f.sessions.Teams.CheckLink(ctx, "north", 5000000005)
	if err != nil {
		t.Fatal(err)
	}
	f.apply(t, func(ctx context.Context, tx pgx.Tx) error {
		_, err := link.Apply(ctx, tx)
		return err
	})
	f.checkMember(t, adminID, "PLAYER:true")
	version := f.scalar(t, "SELECT version::text FROM team_member WHERE id=$1", northDima)
	f.admin.call(t, "PATCH", north+"members/"+northDima, `{"role":"ADMIN","expectedVersion":`+version+`}`, 403, "ROLE_REQUIRED")
	check(testutil.DimaTelegram, func() {
		f.transition(t, at, 11, true)
	})
	check(1, func() {
		f.apply(t, func(ctx context.Context, tx pgx.Tx) error {
			return teams.Depart(ctx, tx, northChat, 1, at)
		})
	})
	check(1, func() {
		access := f.sessions.Teams
		access.Members = absent{}
		link, err := access.CheckLink(ctx, "north", 1)
		if err != nil {
			t.Fatal(err)
		}
		f.apply(t, func(ctx context.Context, tx pgx.Tx) error {
			_, err := link.Apply(ctx, tx)
			return err
		})
	})
	check(testutil.DimaTelegram, func() {
		// Simulate an independent recovery, role edit and departure between
		// preparation and apply. The previous grant has already been revoked.
		f.exec(t, "UPDATE team_member SET role='ADMIN', active=true, version=version+1 WHERE id=$1", adminID)
		version := f.scalar(t, "SELECT version::text FROM team_member WHERE id=$1", northDima)
		f.admin.call(t, "PATCH", north+"members/"+northDima, `{"role":"CAPTAIN","expectedVersion":`+version+`}`, 200, "")
		f.apply(t, func(ctx context.Context, tx pgx.Tx) error {
			return teams.Depart(ctx, tx, northChat, 5000000005, at+1)
		})
	})
	if n := f.scalar(t, "SELECT count(*)::text FROM audit_log WHERE action='ADMIN_RECOVERED'"); n != "0" {
		t.Fatalf("stale recovery audits: %s", n)
	}
	b.status["5000000003"] = "member"
	if _, err := c.Setup(ctx, northChat, testutil.DimaTelegram); !errors.Is(err, teams.ErrRoleRequired) {
		t.Fatalf("no longer a Telegram admin: %v", err)
	}
	b.status["5000000003"] = "administrator"
	if _, err := c.Setup(ctx, northChat, testutil.DimaTelegram); err != nil {
		t.Fatal(err)
	}
	f.checkMember(t, northDima, "ADMIN:true")
}

func TestSameSecondMembershipChanges(t *testing.T) {
	f := setup(t)
	at := f.sessions.Now().Unix()
	f.returnToNorth(t)
	f.promote(t)
	f.transition(t, at, 12, true)
	f.transition(t, at, 11, false)
	f.checkMember(t, northDima, "PLAYER:true")
	f.promote(t)
	f.transition(t, at, 12, true)
	f.transition(t, at, 11, false)
	f.checkMember(t, northDima, "ADMIN:true")
	f.transition(t, at, 13, false)
	f.transition(t, at, 14, true)
	f.checkMember(t, northDima, "PLAYER:false")
	f.returnToNorth(t)
	f.promote(t)
	f.transition(t, at, 15, false)
	f.checkMember(t, northDima, "PLAYER:false")
	f.returnToNorth(t)
	f.promote(t)
	f.transition(t, at, 16, true)
	f.checkMember(t, northDima, "ADMIN:true")
	f.transition(t, at, 17, false)
	f.returnToNorth(t)
	f.promote(t)
	// A second exit in this same second can be overtaken by its return.
	f.transition(t, at, 20, true)
	f.transition(t, at, 19, false)
	f.checkMember(t, northDima, "PLAYER:true")
}

func (f fixture) draftFor(t *testing.T, c client, path, member string) string {
	t.Helper()
	body := `{"joinCreator":false,"fields":{"title":"Игра","format":"ONLINE","instructions":"В чате","startsAt":"` + f.sessions.Now().Add(48*time.Hour).Format(time.RFC3339) + `","captainId":"` + member + `"}}`
	return decode[games.Detail](t, c.call(t, "POST", path+"games", body, 201, "")).Game.ID
}

func TestGameAssignmentsAfterReturn(t *testing.T) {
	f := setupAt(t, time.Now().UTC().Truncate(time.Second))
	ctx := t.Context()
	at := f.sessions.Now().Unix()
	id := f.draftFor(t, f.dima, north, northDima)
	other := f.draftFor(t, f.eva, bridges, bridgesDima)
	archived := f.draftFor(t, f.dima, north, northDima)
	f.exec(t, `UPDATE game SET status='FINISHED', archived_at=now(), roster_frozen_at=now(), roster_snapshot='{}' WHERE id=$1`, archived)
	drafts := fmt.Sprintf(`"drafts":[{"gameId":%q,"expectedVersion":1}]`, id)
	preview := decode[games.Preview](t, f.dima.call(t, "POST", north+"schedule/preview", "{"+drafts+"}", 200, ""))
	f.dima.call(t, "POST", north+"schedule/publish", "{"+drafts+`,"expectedPreviewVersion":"`+preview.PreviewVersion+`"}`, 200, "")
	f.transition(t, at, 10, false)
	f.returnToNorth(t)

	path := north + "games/" + id
	patch := fmt.Sprintf(`{"expectedVersion":3,"confirmedStartsAt":%q,"fields":`, f.sessions.Now().Add(48*time.Hour).Format(time.RFC3339))
	checkPlayer := func() {
		t.Helper()
		card := decode[games.Detail](t, f.dima.call(t, "GET", path, "", 200, ""))
		if card.Game.Captain != nil || card.Management != nil || card.Game.Actions.CanManage ||
			card.Game.Actions.CanCancel || card.Game.Actions.CanRemind {
			t.Fatal("returning player retained a revoked game assignment")
		}
	}
	checkPlayer()
	f.dima.call(t, "PATCH", path, patch+`{"capacity":7}}`, 404, "NOT_FOUND")
	f.dima.call(t, "GET", north+"members?gameId="+id, "", 403, "ROLE_REQUIRED")
	lookup := func(ctx context.Context, teamID, gameID string) (string, error) {
		var captain string
		err := f.pool.QueryRow(ctx, "SELECT coalesce(captain_id::text,'') FROM game WHERE team_id=$1 AND id=$2", teamID, gameID).Scan(&captain)
		return captain, err
	}
	if _, err := f.sessions.Teams.RequireGameAccess(ctx, testutil.North, id, testutil.Dima, teams.ManageGame, lookup); !errors.Is(err, teams.ErrRoleRequired) {
		t.Fatalf("raw game lookup still grants authority: %v", err)
	}
	s := roster.Service{DB: f.pool, Access: f.sessions.Teams}
	_, err := s.ChangeLimits(ctx, roster.LimitsCommand{
		Command:         roster.Command{Key: uuid.NewString(), TeamID: testutil.North, GameID: id, Caller: roster.Callback(testutil.Dima)},
		ExpectedVersion: 3, Capacity: 7, WaitlistEnabled: true,
	})
	if !errors.Is(err, teams.ErrRoleRequired) {
		t.Fatalf("old captain could manage roster: %v", err)
	}
	f.dima.call(t, "GET", bridges+"games/"+other, "", 200, "")
	if got := f.scalar(t, "SELECT captain_id FROM game WHERE id=$1 AND status='FINISHED' AND roster_snapshot='{}'", archived); got != northDima {
		t.Fatalf("archive changed: %s", got)
	}
	d := decode[games.Detail](t, f.admin.call(t, "GET", path, "", 200, ""))
	if d.Game.Captain != nil || d.Game.Roster.Capacity != 8 {
		t.Fatalf("stale assignment or unauthorized write: %+v", d.Game)
	}
	f.admin.call(t, "PATCH", path, patch+`{"captainId":"`+northDima+`"}}`, 200, "")
	f.transition(t, at, 10, false)
	f.transition(t, at, 11, true)
	assigned := decode[games.Detail](t, f.dima.call(t, "GET", path, "", 200, ""))
	if assigned.Management == nil || !assigned.Game.Actions.CanManage {
		t.Fatal("new captain assignment missing")
	}
	f.dima.call(t, "GET", north+"members?gameId="+id, "", 200, "")
	if _, err := f.sessions.Teams.RequireGameAccess(ctx, testutil.North, id, testutil.Dima, teams.ManageGame, lookup); err != nil {
		t.Fatal(err)
	}
	// A break while reading the game must invalidate the lookup too.
	overlap := func(ctx context.Context, teamID, gameID string) (string, error) {
		member, err := lookup(ctx, teamID, gameID)
		f.transition(t, at, 12, false)
		f.returnToNorth(t)
		return member, err
	}
	if _, err := f.sessions.Teams.RequireGameAccess(ctx, testutil.North, id, testutil.Dima, teams.ManageGame, overlap); !errors.Is(err, teams.ErrRoleRequired) {
		t.Fatalf("stale in-flight game lookup: %v", err)
	}
	checkPlayer()
}

func TestCaptainDepartureDuringTransfer(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	f := setupAt(t, now)
	id := f.draftFor(t, f.admin, north, northDima)
	drafts := fmt.Sprintf(`"drafts":[{"gameId":%q,"expectedVersion":1}]`, id)
	preview := decode[games.Preview](t, f.admin.call(t, "POST", north+"schedule/preview", "{"+drafts+"}", 200, ""))
	f.admin.call(t, "POST", north+"schedule/publish", "{"+drafts+`,"expectedPreviewVersion":"`+preview.PreviewVersion+`"}`, 200, "")
	player := f.scalar(t, "SELECT id FROM team_member WHERE team_id=$1 AND display_name='Юля'", testutil.North)
	manual := f.scalar(t, "SELECT id FROM team_member WHERE team_id=$1 AND display_name='Петя'", testutil.North)
	f.exec(t, `INSERT INTO registration(team_id,game_id,member_id,added_by,status,queue_seq)
		VALUES($1,$2,$3,$3,'MAIN',1)`, testutil.North, id, player)
	f.exec(t, `INSERT INTO captain_task(team_id,game_id,assignee_id,kind,reason_key,status)
		VALUES($1,$2,$3,'CHECK_BOOKING','check','OPEN'), ($1,$2,$3,'SOURCE_CHANGED','review','OPEN'),
			($1,$2,$3,'BOOK_NOW','old','DONE')`, testutil.North, id, northDima)

	reply := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		body := fmt.Sprintf(`{"expectedVersion":2,"confirmedStartsAt":%q,"fields":{"captainId":%q}}`,
			now.Add(48*time.Hour).Format(time.RFC3339), manual)
		reply <- f.admin.request("PATCH", north+"games/"+id, uuid.NewString(), body)
	}()
	f.transition(t, now.Unix(), 42, false)
	result := <-reply
	winner := manual
	if result.Code != http.StatusOK {
		checkResponse(t, result, http.StatusConflict, "VERSION_CONFLICT")
		winner = player
	}
	f.checkMember(t, northDima, "PLAYER:false")
	got := f.scalar(t, `SELECT captain_id FROM game g WHERE id=$1 AND version=3
		AND (SELECT count(*) FROM captain_task WHERE game_id=g.id AND status='OPEN'
			AND assignee_id=g.captain_id AND version=2)=2
		AND EXISTS (SELECT FROM captain_task WHERE game_id=g.id AND status='DONE'
			AND assignee_id=$2 AND version=1)`, id, northDima)
	if got != winner {
		t.Fatalf("concurrent transfer: got %s, want %s", got, winner)
	}
}

func TestDelayedGapPreservesOnlyNewAssignments(t *testing.T) {
	f := setup(t)
	access := f.sessions.Teams
	at := access.Now()
	old := f.draftFor(t, f.admin, north, northDima)
	now := at.Add(2 * time.Minute)
	access.Now = func() time.Time { return now }
	mux := http.NewServeMux()
	api.RegisterGames(mux, f.sessions, games.Service{Pool: f.pool, Access: access})
	f.admin.Handler = mux
	fresh := f.draftFor(t, f.admin, north, northDima)
	f.admin.call(t, "PATCH", north+"games/"+old, `{"expectedVersion":1,"fields":{"capacity":9}}`, 200, "")
	if _, err := access.RequireAccess(t.Context(), testutil.North, testutil.Dima, teams.Participate); err != nil {
		t.Fatal(err)
	}
	f.transition(t, at.Add(time.Minute).Unix(), 10, false)
	f.checkMember(t, northDima, "PLAYER:true")
	f.dima.call(t, "GET", north+"games/"+old, "", 404, "NOT_FOUND")

	f.transition(t, at.Add(time.Minute).Unix(), 9, false)
	f.dima.call(t, "GET", north+"games/"+fresh, "", 200, "")
	now = now.Add(time.Second)
	access.Members = absent{}
	if _, err := access.RequireAccess(t.Context(), testutil.North, testutil.Dima, teams.Participate); !errors.Is(err, teams.ErrNotFound) {
		t.Fatalf("negative check: %v", err)
	}
	f.returnToNorth(t)
	f.dima.call(t, "GET", north+"games/"+fresh, "", 404, "NOT_FOUND")
}

func TestOverlappingNegativeLinkAndPromotion(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	id := f.draftFor(t, f.admin, north, northDima)
	access := f.sessions.Teams
	at := access.Now()
	access.Now = func() time.Time { return at.Add(time.Minute) }
	access.Members = absent{}
	negative, err := access.CheckLink(ctx, "north", testutil.DimaTelegram)
	if err != nil {
		t.Fatal(err)
	}
	access.Now = func() time.Time { return at.Add(2 * time.Minute) }
	access.Members = f.checker
	if _, err := access.RequireAccess(ctx, testutil.North, testutil.Dima, teams.Participate); err != nil {
		t.Fatal(err)
	}
	f.sessions.Teams = access
	mux := http.NewServeMux()
	api.RegisterManagement(mux, f.sessions)
	api.RegisterGames(mux, f.sessions, games.Service{Pool: f.pool, Access: access})
	f.admin.Handler = mux
	f.promote(t)
	other := f.draftFor(t, f.admin, north, northDima)
	f.apply(t, func(ctx context.Context, tx pgx.Tx) error {
		_, err := negative.Apply(ctx, tx)
		return err
	})
	f.checkMember(t, northDima, "ADMIN:true")
	version := f.scalar(t, "SELECT version::text FROM team_member WHERE id=$1", northDima)
	f.admin.call(t, "PATCH", north+"members/"+northDima, `{"role":"PLAYER","expectedVersion":`+version+`}`, 200, "")
	f.dima.call(t, "GET", north+"games/"+id, "", 404, "NOT_FOUND")
	f.dima.call(t, "GET", north+"games/"+other, "", 200, "")
}

func TestNegativeLinkFromInactiveMemberCannotUndoReentry(t *testing.T) {
	f := setup(t)
	f.transition(t, f.sessions.Now().Unix(), 1, false)
	access := f.sessions.Teams
	access.Members = absent{}
	old, err := access.CheckLink(t.Context(), "north", testutil.DimaTelegram)
	if err != nil {
		t.Fatal(err)
	}
	f.returnToNorth(t)
	id := f.draftFor(t, f.admin, north, northDima)
	f.apply(t, func(ctx context.Context, tx pgx.Tx) error {
		_, err := old.Apply(ctx, tx)
		return err
	})
	f.dima.call(t, "GET", north+"games/"+id, "", 200, "")
}

func TestOlderEventCannotHideNewerNegativeCheck(t *testing.T) {
	f := setup(t)
	f.returnToNorth(t)
	id := f.draftFor(t, f.admin, north, northDima)
	access := f.sessions.Teams
	at := access.Now()
	access.Now = func() time.Time { return at.Add(time.Minute) }
	access.Members = absent{}
	negative, err := access.CheckLink(t.Context(), "north", testutil.DimaTelegram)
	if err != nil {
		t.Fatal(err)
	}
	f.transition(t, at.Unix()-1, 1, false)
	f.dima.call(t, "GET", north+"games/"+id, "", 200, "")
	f.apply(t, func(ctx context.Context, tx pgx.Tx) error {
		_, err := negative.Apply(ctx, tx)
		return err
	})
	f.checkMember(t, northDima, "PLAYER:false")
	f.returnToNorth(t)
	f.dima.call(t, "GET", north+"games/"+id, "", 404, "NOT_FOUND")
}
