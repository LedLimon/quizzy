package games_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/LedLimon/quizzy/backend/internal/games"
	"github.com/LedLimon/quizzy/backend/internal/identity"
	"github.com/LedLimon/quizzy/backend/internal/teams"
	"github.com/LedLimon/quizzy/backend/internal/testutil"
)

func resultCommand(version int, score, place, total string, ids ...string) games.Command {
	attended, _ := json.Marshal(append([]string{}, ids...))
	return command(fmt.Sprintf(`{"expectedVersion":%d,"score":%s,"place":%s,"totalTeams":%s,"attendedRegistrationIds":%s}`,
		version, score, place, total, attended))
}

func TestGameResult(t *testing.T) {
	s := setupGames(t)
	ctx := t.Context()
	const team = testutil.North
	assigned := memberID(t, s.Pool, team, julia)
	body := strings.Replace(draftBody, `"season"`, `"captainId":"`+assigned+`","season"`, 1)
	game := createGame(t, s, command(body)).Game
	id := game.ID
	cancelled := createGame(t, s, command(draftBody)).Game.ID
	other, err := s.CreateDraft(ctx, testutil.Bridges, s.eva, command(draftBody))
	if err != nil {
		t.Fatal(err)
	}
	first := resultCommand(0, "null", "null", "null")
	reject := func(gameID string, caller identity.Actor, cmd games.Command, want error) {
		t.Helper()
		_, err := s.SaveResult(ctx, team, gameID, caller, cmd)
		if !errors.Is(err, want) {
			t.Fatalf("save %s: got %v, want %v", gameID, err, want)
		}
	}
	reject(id, s.dima, first, games.ErrState)
	publish(t, s, confirm(preview(t, s, id, cancelled), id, cancelled))
	seedLineup(t, s, id)
	seedLineup(t, s, cancelled)
	reject(id, s.dima, first, games.ErrState)
	_, err = s.CancelGame(ctx, team, cancelled, s.dima, command(`{"expectedVersion":2,"reason":null}`))
	if err != nil {
		t.Fatal(err)
	}
	reject(cancelled, s.dima, first, games.ErrState)
	// Let the lifecycle worker catch up, independently of the session clock.
	worker := s.Service
	worker.Access.Now = func() time.Time { return game.Conditions.StartsAt.Add(4 * time.Hour) }
	if err := worker.ProcessLifecycle(ctx); err != nil {
		t.Fatal(err)
	}
	detail := func() games.Detail {
		t.Helper()
		got, err := s.GetGame(ctx, team, id, s.julia)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	initial := detail()
	if initial.Game.Result != nil || initial.Snapshot == nil || !initial.Game.CanEditResult {
		t.Fatalf("expected unknown attendance and assigned captain: %+v", initial)
	}
	lineup := initial.Snapshot.Lineup
	main, guest := lineup.Main[0].RegistrationID, lineup.Main[1].RegistrationID
	reserve := lineup.Waitlist[1].RegistrationID
	history := func() string {
		t.Helper()
		var value string
		err := s.Pool.QueryRow(ctx, `SELECT jsonb_build_array(to_jsonb(g),
			(SELECT jsonb_agg(r ORDER BY queue_seq) FROM registration r WHERE game_id=g.id),
			(SELECT schedule_revision FROM team WHERE id=g.team_id),
			(SELECT jsonb_agg(j ORDER BY j.id) FROM delivery_job j))::text FROM game g WHERE id=$1`, id).Scan(&value)
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	before := history()
	save := func(caller identity.Actor, cmd games.Command) games.Result {
		t.Helper()
		saved, err := s.SaveResult(ctx, team, id, caller, cmd)
		if err != nil {
			t.Fatalf("save %s: %v", cmd.Body, err)
		}
		return saved
	}

	first = resultCommand(0, "null", "null", "null", main, guest)
	original := save(s.dima, first)
	if original.Version != 1 || original.Score != nil || original.Place != nil || original.TotalTeams != nil ||
		len(original.AttendedRegistrationIDs) != 2 || !reflect.DeepEqual(detail().Game.Result, &original) {
		t.Fatalf("attendance only: %+v", original)
	}
	edit := resultCommand(1, "48.5", "3", "25", guest, reserve)
	// Force the audit insert to fail after replacing attendance. The same
	// idempotency key and version must still be usable after rollback.
	execGameSQL(t, s, "ALTER TABLE audit_log ADD CONSTRAINT fail_result CHECK (action <> 'GAME_RESULT_SAVED') NOT VALID")
	if _, err := s.SaveResult(ctx, team, id, s.julia, edit); err == nil || !reflect.DeepEqual(detail().Game.Result, &original) {
		t.Fatal("failed audit committed a partial edit")
	}
	execGameSQL(t, s, "ALTER TABLE audit_log DROP CONSTRAINT fail_result")
	changed := save(s.julia, edit)
	if changed.Version != 2 || changed.Score == nil || *changed.Score != "48.5" ||
		changed.Place == nil || *changed.Place != 3 || changed.TotalTeams == nil || *changed.TotalTeams != 25 ||
		len(changed.AttendedRegistrationIDs) != 2 || !slices.Contains(changed.AttendedRegistrationIDs, guest) ||
		!slices.Contains(changed.AttendedRegistrationIDs, reserve) {
		t.Fatalf("replacement: %+v", changed)
	}
	reject(id, s.dima, edit, games.ErrVersion)
	if !reflect.DeepEqual(save(s.dima, first), original) {
		t.Fatal("retry did not return the original result")
	}
	checkLifecycle(t, s, `SELECT updated_by=$2 AND version=2 AND
		(SELECT count(*) FROM audit_log WHERE entity_id=$1 AND action='GAME_RESULT_SAVED')=2 AND
		EXISTS (SELECT FROM audit_log WHERE entity_id=$1 AND actor_id=$3 AND changes->>'version'='2'
			AND changes->'added' = jsonb_build_array($4::text) AND changes->'removed' = jsonb_build_array($5::text)
			AND action='GAME_RESULT_SAVED') FROM game_result WHERE game_id=$1`, id, assigned, julia, reserve, main)

	// A new service reads the same result in both archives, including the
	// personal history of the player who missed the game.
	s.Service = games.Service{Pool: s.Pool, Access: s.Access}
	for _, mine := range []bool{false, true} {
		page, err := s.PlayerGames(ctx, s.julia, games.ScheduleFilter{TeamID: team, Archive: true, Mine: mine, Limit: 20})
		i := slices.IndexFunc(page, func(item games.PersonalGame) bool { return item.Game.ID == id })
		if err != nil || i < 0 || !reflect.DeepEqual(page[i].Game.Result, &changed) {
			t.Fatalf("archive mine=%t: %+v %v", mine, page, err)
		}
	}
	var left, wrongGame, wrongTeam string
	err = s.Pool.QueryRow(ctx, `INSERT INTO registration(team_id,game_id,guest_name,added_by,status,queue_seq)
		SELECT team_id,id,'Маша',captain_id,'MAIN',1 FROM game WHERE id=$1 RETURNING id`, other.Game.ID).Scan(&wrongTeam)
	if err != nil {
		t.Fatal(err)
	}
	err = s.Pool.QueryRow(ctx, `SELECT (SELECT id FROM registration WHERE game_id=$1 AND status='LEFT'),
		(SELECT id FROM registration WHERE game_id=$2 AND queue_seq=2)`, id, cancelled).Scan(&left, &wrongGame)
	if err != nil {
		t.Fatal(err)
	}
	for _, foreign := range []string{wrongTeam, wrongGame} {
		_, err := s.Pool.Exec(ctx, "INSERT INTO game_attendance(team_id,game_id,registration_id) VALUES ($1,$2,$3)", team, id, foreign)
		requireForeignKey(t, err, "game_attendance_team_id_game_id_registration_id_fkey")
	}
	for _, bad := range []games.Command{
		resultCommand(2, "-0.1", "3", "25"), resultCommand(2, "0", "0", "25"),
		resultCommand(2, "0", "1", "0"), resultCommand(2, "0", "3", "2"),
		resultCommand(2, "1", "2.5", "25"), resultCommand(2, "0", "3", "25.5"),
		resultCommand(2, "0", "1", "2147483648"), resultCommand(2, "1", "1", "1", guest, guest),
		resultCommand(2, "1", "1", "1", guest, strings.ToUpper(guest)),
		resultCommand(2, "1", "1", "1", guest, left), resultCommand(2, "1", "1", "1", wrongTeam),
		resultCommand(2, "1", "1", "1", wrongGame), resultCommand(2, "1", "1", "1", uuid.NewString()),
		resultCommand(2, "1e-20000", "1", "1"), resultCommand(2, "-1e-500", "1", "1"),
	} {
		var validation *games.ValidationError
		if _, err := s.SaveResult(ctx, team, id, s.dima, bad); !errors.As(err, &validation) {
			t.Fatalf("expected validation error for %s, got %v", bad.Body, err)
		}
	}
	if _, err := s.SaveResult(ctx, testutil.Bridges, id, s.dima, first); !errors.Is(err, teams.ErrNotFound) {
		t.Fatalf("wrong team in path: %v", err)
	}
	// A past assignment in the snapshot cannot authorize even a replay.
	execGameSQL(t, s, `UPDATE team_member SET revoked_version=version+1, version=version+1,
		revoked_before=$2 WHERE id=$1`, assigned, game.Conditions.StartsAt)
	reject(id, s.julia, edit, teams.ErrRoleRequired)
	reject(id, s.julia, resultCommand(2, "1", "1", "1"), teams.ErrRoleRequired)
	after := detail()
	if after.Game.CanEditResult || !reflect.DeepEqual(after.Game.Result, &changed) || !reflect.DeepEqual(initial.Snapshot, after.Snapshot) {
		t.Fatalf("rejected update changed history or retained authority: %+v", after)
	}
	zero := save(s.dima, resultCommand(2, "0", "null", "null"))
	if zero.Version != 3 || zero.Score == nil || *zero.Score != "0" || zero.Place != nil || zero.TotalTeams != nil ||
		zero.AttendedRegistrationIDs == nil || len(zero.AttendedRegistrationIDs) != 0 || !reflect.DeepEqual(detail().Game.Result, &zero) {
		t.Fatalf("zero score and attendance: %+v", zero)
	}
	place := save(s.dima, resultCommand(3, "null", "1", "null"))
	total := save(s.dima, resultCommand(4, "null", "null", "1"))
	if place.Score != nil || place.Place == nil || *place.Place != 1 || place.TotalTeams != nil ||
		total.Score != nil || total.Place != nil || total.TotalTeams == nil || *total.TotalTeams != 1 {
		t.Fatal("place and totalTeams must be independently nullable")
	}
	const decimal = "48.50000000000000001"
	precise := save(s.dima, resultCommand(5, decimal, "null", "null"))
	if precise.Score == nil || *precise.Score != decimal || !reflect.DeepEqual(detail().Game.Result, &precise) {
		t.Fatal("score lost precision")
	}
	if history() != before {
		t.Fatal("saving results changed game, registrations, schedule or deliveries")
	}
}
