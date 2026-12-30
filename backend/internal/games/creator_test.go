package games_test

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/LedLimon/quizzy/backend/internal/games"
	"github.com/LedLimon/quizzy/backend/internal/testutil"
)

func TestPublishWithCreator(t *testing.T) {
	s := setupGames(t)
	ctx := t.Context()
	creator := memberID(t, s.Pool, testutil.North, julia)
	captain := memberID(t, s.Pool, testutil.North, peter)
	execGameSQL(t, s, "UPDATE team_member SET role='CAPTAIN' WHERE id=$1", creator)
	body := strings.NewReplacer(`"joinCreator":false`, `"joinCreator":true`, `"title":`,
		`"minToBook":1,"capacity":1,"captainId":"`+captain+`","title":`).Replace(draftBody)
	first, err := s.CreateDraft(ctx, testutil.North, s.julia, command(body))
	if err != nil {
		t.Fatal(err)
	}
	id := first.Game.ID
	second := createGame(t, s, command(strings.Replace(body, "01-01", "01-02", 1))).Game.ID
	without := createGame(t, s, command(strings.Replace(draftBody, "01-01", "01-03", 1))).Game.ID
	ids := []string{id, second, without}
	execGameSQL(t, s, "UPDATE team_member SET role='PLAYER',display_name='Юлия' WHERE id=$1", creator)
	p := preview(t, s, ids...)
	if len(p.Games) != 3 || len(p.Warnings) != 0 || !strings.Contains(p.PinText, "1/1 · Юлия") ||
		strings.Contains(p.PinText, "Пора бронировать") || strings.Contains(p.PinText, "До брони") || p.Games[2].Roster.MainCount != 0 {
		t.Fatalf("unexpected preview: %+v", p)
	}
	for _, g := range p.Games[:2] {
		if g.Roster.MainCount != 1 || g.RosterVersion != 0 || g.MyRegistration != nil || g.Estimate == nil ||
			g.Estimate.GamePerPersonKopecks == nil || *g.Estimate.GamePerPersonKopecks != 210000 {
			t.Fatalf("expected a projected place and price on a draft: %+v", g)
		}
	}
	checkUnpublished := func() {
		t.Helper()
		checkPublication(t, s, 0, 0, 0)
		var clean bool
		err := s.Pool.QueryRow(ctx, `SELECT NOT EXISTS(SELECT FROM registration)
			AND NOT EXISTS(SELECT FROM captain_task)
			AND NOT EXISTS(SELECT FROM game WHERE next_seq<>1 OR roster_version<>0 OR threshold_cycle<>0)
			AND NOT EXISTS(SELECT FROM audit_log WHERE action='REGISTRATION_JOINED')
			AND NOT EXISTS(SELECT FROM command_result WHERE operation='publishSchedule')`).Scan(&clean)
		if err != nil || !clean {
			t.Fatalf("partial publication: %v", err)
		}
	}
	checkUnpublished()
	cmd := confirm(p, ids...)
	execGameSQL(t, s, "UPDATE team_member SET active=false WHERE id=$1", creator)
	var invalid *games.InactiveCreator
	if _, err := s.Publish(ctx, testutil.North, s.dima, cmd); !errors.As(err, &invalid) {
		t.Fatalf("inactive creator accepted at confirmation: %v", err)
	}
	if _, err := s.Preview(ctx, testutil.North, s.dima, batch(id)); !errors.As(err, &invalid) {
		t.Fatalf("inactive creator accepted at preview: %v", err)
	}
	checkUnpublished()
	execGameSQL(t, s, "UPDATE team_member SET active=true WHERE id=$1", creator)
	for _, gameID := range []string{id, without} {
		clear := command(`{"expectedVersion":1,"clearInactiveCreator":true,"fields":{}}`)
		if _, err := s.EditGame(ctx, testutil.North, gameID, s.dima, clear); !errors.Is(err, games.ErrState) {
			t.Fatalf("cleared active or absent opt-in: %v", err)
		}
	}
	// Fail the second registration after the first game has reached its threshold.
	execGameSQL(t, s, `ALTER TABLE registration ADD CONSTRAINT stop_second CHECK (game_id <> '`+second+`')`)
	if _, err := s.Publish(ctx, testutil.North, s.dima, cmd); err == nil {
		t.Fatal("expected second registration to fail")
	}
	checkUnpublished()
	execGameSQL(t, s, "ALTER TABLE registration DROP CONSTRAINT stop_second")
	pub := publish(t, s, cmd)
	if !reflect.DeepEqual(pub, publish(t, s, cmd)) {
		t.Fatal("publication replay changed the saved response")
	}
	checkPublication(t, s, 3, 1, 1)
	var correct bool
	err = s.Pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM registration)=2
		AND (SELECT count(*) FROM captain_task)=2
		AND (SELECT count(*) FROM audit_log WHERE action='REGISTRATION_JOINED')=2
		AND (SELECT count(*) FROM game g JOIN registration r ON g.id=r.game_id
			JOIN captain_task t ON t.game_id=g.id
			JOIN team_member m ON m.id=g.join_creator_id
			JOIN audit_log a ON a.entity_id=g.id AND a.action='REGISTRATION_JOINED'
			WHERE g.version=2 AND g.roster_version=1 AND g.next_seq=2 AND g.threshold_cycle=1
				AND r.member_id=m.id AND r.added_by=m.id AND r.status='MAIN' AND r.queue_seq=1
				AND t.kind='BOOK_NOW' AND t.assignee_id=$1 AND t.data->>'mainCount'='1'
				AND a.actor_id=m.user_id AND a.changes->>'registrationId'=r.id::text)=2`, captain).Scan(&correct)
	if err != nil || !correct {
		t.Fatalf("creator, queue, audit or threshold mismatch: %v", err)
	}
	detail, err := s.GetManagedGame(ctx, testutil.North, id, s.dima)
	if err != nil || len(detail.Lineup.Main) != 1 || *detail.Lineup.Main[0].MemberID != creator ||
		detail.Game.MyRegistration != nil || detail.Game.Roster != p.Games[0].Roster {
		t.Fatalf("published roster: %+v, %v", detail, err)
	}
}
