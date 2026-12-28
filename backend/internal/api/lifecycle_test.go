package api_test

import (
	"encoding/json"
	"net/http"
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

func TestGameLifecycleHTTP(t *testing.T) {
	pool, id := testutil.RegistrationGame(t)
	clock := time.Now().UTC().Truncate(time.Second)
	now := func() time.Time { return clock }
	access := teams.Access{Pool: pool, Now: now, Members: &membership{}}
	sessions := identity.Sessions{Pool: pool, Now: now, Teams: access, BotToken: testToken}
	mux := http.NewServeMux()
	api.RegisterAuth(mux, sessions)
	api.RegisterGames(mux, sessions, games.Service{Pool: pool, Access: access})
	anon := client{Handler: mux}
	c := anon.login(t, uuid.NewString(), signed(dima, "north", clock), clock.Add(time.Hour))
	const team = "/api/v1/teams/" + testutil.North
	item := team + "/games/" + id
	path := item + "/cancel"
	key := uuid.NewString()
	const body = `{"expectedVersion":1,"reason":"Площадка закрыта"}`
	checkError(t, gameCall(anon, "POST", path, key, body), 401, "SESSION_EXPIRED")
	noCSRF := c
	noCSRF.csrf = ""
	checkError(t, gameCall(noCSRF, "POST", path, key, body), 403, "INVALID_CSRF")
	checkError(t, gameCall(c, "POST", strings.Replace(path, testutil.North, testutil.Bridges, 1), key, body), 404, "NOT_FOUND")
	for _, invalid := range []string{`{"expectedVersion":1}`, `{"expectedVersion":1,"reason":" "}`,
		`{"expectedVersion":0,"reason":null}`, `{"expectedVersion":1,"reason":null,"status":"FINISHED"}`} {
		r := gameCall(c, "POST", path, key, invalid)
		if r.Code != 422 || !strings.Contains(r.Body.String(), `"code":"VALIDATION_ERROR"`) {
			t.Fatalf("validation: %d %s", r.Code, r.Body)
		}
	}
	checkError(t, gameCall(c, "POST", path, key, `{"expectedVersion":2,"reason":null}`), 409, "VERSION_CONFLICT")
	got := gameCall(c, "POST", path, key, body)
	var detail struct {
		Game     games.Game
		Lineup   *games.Lineup
		Snapshot *struct {
			FrozenAt time.Time
			Lineup   games.Lineup
		}
		Management *games.Management
	}
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &detail) != nil || detail.Game.Status != "CANCELLED" ||
		detail.Game.Version != 2 || detail.Game.CancellationReason == nil || *detail.Game.CancellationReason != "Площадка закрыта" ||
		detail.Game.ArchivedAt == nil || !detail.Game.ArchivedAt.Equal(clock) || detail.Game.Actions != (games.Actions{}) ||
		detail.Management != nil || detail.Lineup != nil || detail.Snapshot == nil || !detail.Snapshot.FrozenAt.Equal(clock) ||
		detail.Snapshot.Lineup.Main == nil || detail.Snapshot.Lineup.Waitlist == nil || !strings.Contains(got.Body.String(), `"lineup":null`) {
		t.Fatalf("cancel: %d %s", got.Code, got.Body)
	}
	for _, again := range []string{gameCall(c, "POST", path, key, body).Body.String(), gameCall(c, "GET", item, "", "").Body.String()} {
		if again != got.Body.String() {
			t.Fatalf("archived detail changed: %s vs %s", again, got.Body)
		}
	}
	checkError(t, gameCall(c, "POST", path, key, `{"expectedVersion":1,"reason":null}`), 409, "IDEMPOTENCY_CONFLICT")
	checkError(t, gameCall(c, "POST", path, uuid.NewString(), body), 409, "INVALID_STATE")
	checkError(t, gameCall(c, "PATCH", item, uuid.NewString(), `{"expectedVersion":2,"fields":{"note":"Поздно"}}`), 409, "INVALID_STATE")
	if _, err := pool.Exec(t.Context(), `UPDATE team_member SET active=false WHERE team_id=$1 AND user_id=$2`, testutil.North, testutil.Dima); err != nil {
		t.Fatal(err)
	}
	checkError(t, gameCall(c, "GET", item, "", ""), 404, "NOT_FOUND")
	checkError(t, gameCall(c, "POST", path, key, body), 404, "NOT_FOUND")
}
