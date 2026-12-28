package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/LedLimon/quizzy/backend/internal/api"
	"github.com/LedLimon/quizzy/backend/internal/games"
	"github.com/LedLimon/quizzy/backend/internal/identity"
	"github.com/LedLimon/quizzy/backend/internal/teams"
	"github.com/LedLimon/quizzy/backend/internal/testutil"
)

func TestGameResultHTTP(t *testing.T) {
	ctx := t.Context()
	pool, id := testutil.RegistrationGame(t)
	clock := time.Now().UTC().Truncate(time.Second)
	now := func() time.Time { return clock }
	access := teams.Access{Pool: pool, Now: now, Members: &archiveMembers{}}
	sessions := identity.Sessions{Pool: pool, Now: now, Teams: access, BotToken: testToken}
	service := games.Service{Pool: pool, Access: access}
	mux := http.NewServeMux()
	api.RegisterAuth(mux, sessions)
	api.RegisterGames(mux, sessions, service)
	anon := client{Handler: mux}
	login := func(user string) client {
		return anon.login(t, uuid.NewString(), signed(user, "north", clock), clock.Add(time.Hour))
	}
	captain := login(dima)
	item := "/api/v1/teams/" + testutil.North + "/games/" + id
	path := item + "/result"
	key := uuid.NewString()
	const empty = `{"expectedVersion":0,"score":null,"place":null,"totalTeams":null,"attendedRegistrationIds":[]}`
	checkError(t, gameCall(anon, "PUT", path, key, empty), 401, "SESSION_EXPIRED")
	noCSRF := captain
	noCSRF.csrf = ""
	checkError(t, gameCall(noCSRF, "PUT", path, key, empty), 403, "INVALID_CSRF")
	checkError(t, gameCall(captain, "PUT", path, "", empty), 422, "VALIDATION_ERROR")
	checkError(t, gameCall(captain, "PUT", path, key, empty), 409, "INVALID_STATE")

	var guest string
	err := pool.QueryRow(ctx, `INSERT INTO registration(team_id,game_id,guest_name,added_by,status,queue_seq)
		SELECT team_id,$1,'Гость',id,'MAIN',1 FROM team_member WHERE team_id=$2 AND user_id=$3
		RETURNING id`, id, testutil.North, testutil.Dima).Scan(&guest)
	if err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(48 * time.Hour)
	if err := service.ProcessLifecycle(ctx); err != nil {
		t.Fatal(err)
	}
	captain = login(dima)
	admin := login(`{"id":5000000005,"first_name":"Гера"}`)
	checkError(t, gameCall(admin, "PUT", path, key, empty), 403, "ROLE_REQUIRED")
	foreign := strings.Replace(path, testutil.North, testutil.Bridges, 1)
	checkError(t, gameCall(captain, "PUT", foreign, key, empty), 404, "NOT_FOUND")
	for _, bad := range []string{
		strings.Replace(empty, `"score":null,`, "", 1),
		strings.Replace(empty, `"score":null`, `"score":"48.5"`, 1),
		strings.Replace(empty, `"place":null`, `"place":3.1`, 1),
		strings.Replace(empty, `"totalTeams":null`, `"totalTeams":1.5`, 1),
		strings.Replace(empty, "[]", "null", 1),
		strings.Replace(empty, "0", "null", 1),
		strings.Replace(empty, "0", "1.5", 1),
		strings.Replace(empty, "0", "-1", 1),
		strings.Replace(empty, "}", `,"teamId":"`+testutil.Bridges+`"}`, 1),
	} {
		r := gameCall(captain, "PUT", path, key, bad)
		if r.Code != 422 || !strings.Contains(r.Body.String(), `"code":"VALIDATION_ERROR"`) {
			t.Fatalf("invalid request %s: %d %s", bad, r.Code, r.Body)
		}
	}

	// Both the initial insert and later edits must have exactly one winner.
	for version := 0; version <= 1; version++ {
		one := strings.Replace(empty, "0", fmt.Sprint(version), 1)
		two := strings.Replace(strings.Replace(one, "null", "48.5", 1), "[]", `["`+guest+`"]`, 1)
		type attempt struct {
			key, body string
			rec       *httptest.ResponseRecorder
		}
		start := make(chan struct{})
		done := make(chan attempt, 2)
		for _, body := range []string{one, two} {
			go func() {
				key := uuid.NewString()
				<-start
				done <- attempt{key, body, gameCall(captain, "PUT", path, key, body)}
			}()
		}
		close(start)
		winner, loser := <-done, <-done
		if winner.rec.Code != 200 {
			winner, loser = loser, winner
		}
		if winner.rec.Code != 200 || winner.rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("PUT: %d %s", winner.rec.Code, winner.rec.Body)
		}
		checkError(t, loser.rec, 409, "VERSION_CONFLICT")
		retry := gameCall(captain, "PUT", path, winner.key, winner.body)
		if retry.Code != 200 || retry.Body.String() != winner.rec.Body.String() {
			t.Fatalf("unexpected replay: %d %s", retry.Code, retry.Body)
		}
		checkError(t, gameCall(captain, "PUT", path, winner.key, loser.body), 409, "IDEMPOTENCY_CONFLICT")
		var detail games.Detail
		read := gameCall(admin, "GET", item, "", "")
		var saved games.Result
		if read.Code != 200 || json.Unmarshal(read.Body.Bytes(), &detail) != nil || detail.Game.CanEditResult ||
			json.Unmarshal(winner.rec.Body.Bytes(), &saved) != nil || saved.Version != int64(version+1) || saved.UpdatedAt.IsZero() ||
			!reflect.DeepEqual(detail.Game.Result, &saved) || saved.AttendedRegistrationIDs == nil ||
			(winner.body == one && (saved.Score != nil || len(saved.AttendedRegistrationIDs) != 0)) ||
			(winner.body == two && (saved.Score == nil || *saved.Score != "48.5" || len(saved.AttendedRegistrationIDs) != 1 || saved.AttendedRegistrationIDs[0] != guest)) {
			t.Fatalf("winner %s, stored %s", winner.rec.Body, read.Body)
		}
	}
	var count int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM audit_log WHERE entity_id=$1", id).Scan(&count); err != nil || count != 2 {
		t.Fatalf("expected one audit per successful PUT, got %d: %v", count, err)
	}
}
