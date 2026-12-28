package api_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/LedLimon/quizzy/backend/internal/api"
	"github.com/LedLimon/quizzy/backend/internal/games"
	"github.com/LedLimon/quizzy/backend/internal/identity"
	"github.com/LedLimon/quizzy/backend/internal/storage"
	"github.com/LedLimon/quizzy/backend/internal/teams"
	"github.com/LedLimon/quizzy/backend/internal/testutil"
)

func TestGameDraftHTTP(t *testing.T) {
	ctx := t.Context()
	pool, err := storage.Open(ctx, testutil.Postgres(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := storage.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	testutil.TwoTeams(t, pool)
	clock := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	now := func() time.Time { return clock }
	adapter := &membership{}
	access := teams.Access{Pool: pool, Now: now, Members: adapter}
	sessions := identity.Sessions{Pool: pool, Now: now, Teams: access, BotToken: testToken}
	mux := http.NewServeMux()
	api.RegisterAuth(mux, sessions)
	api.RegisterGames(mux, sessions, games.Service{Pool: pool, Access: access})
	anon := client{Handler: mux}
	signedIn := anon.login(t, uuid.NewString(), signed(dima, "north", clock), clock.Add(time.Hour))
	collection := "/api/v1/teams/" + testutil.North + "/games"
	body, err := os.ReadFile("../../../contracts/examples/manual-draft.json")
	if err != nil {
		t.Fatal(err)
	}
	key := uuid.NewString()
	checkError(t, gameCall(anon, http.MethodPost, collection, key, string(body)), 401, "SESSION_EXPIRED")
	withoutCSRF := signedIn
	withoutCSRF.csrf = ""
	checkError(t, gameCall(withoutCSRF, http.MethodPost, collection, key, string(body)), 403, "INVALID_CSRF")
	checkError(t, gameCall(signedIn, http.MethodPost, collection, "", string(body)), 422, "VALIDATION_ERROR")
	t.Run("logout during membership verification prevents creation", func(t *testing.T) {
		c := anon.login(t, uuid.NewString(), signed(dima, "", clock.Add(-time.Second)), clock.Add(time.Hour))
		adapter.onCheck = func(int64) {
			adapter.onCheck = nil
			if c.call(logoutPath, uuid.NewString(), "").Code != http.StatusNoContent {
				t.Fatal("logout failed")
			}
		}
		defer func() { adapter.onCheck = nil }()
		checkError(t, gameCall(c, http.MethodPost, collection, uuid.NewString(), string(body)), 401, "SESSION_EXPIRED")
	})
	noGames := gameCall(signedIn, http.MethodGet, "/api/v1/teams/"+testutil.North+"/manage/games", "", "")
	if noGames.Code != 200 || strings.TrimSpace(noGames.Body.String()) != `{"items":[]}` {
		t.Fatalf("bad empty management list: %d %s", noGames.Code, noGames.Body)
	}
	created := gameCall(signedIn, http.MethodPost, collection, key, string(body))
	var detail games.Detail
	if created.Code != http.StatusCreated || created.Header().Get("Cache-Control") != "no-store" ||
		json.Unmarshal(created.Body.Bytes(), &detail) != nil || detail.Game.ID == "" ||
		detail.Game.Status != "DRAFT" || !detail.Game.Actions.CanManage || detail.Lineup.Main == nil ||
		len(detail.Lineup.Main) != 0 || detail.Lineup.Waitlist == nil || detail.Management == nil ||
		detail.Game.Estimate != nil || detail.Game.Conditions.Price.Unit != "UNKNOWN" {
		t.Fatalf("invalid result of createDraft: %d %s", created.Code, created.Body)
	}
	replayed := gameCall(signedIn, http.MethodPost, collection, key, string(body))
	if replayed.Code != http.StatusCreated || replayed.Body.String() != created.Body.String() {
		t.Fatalf("same request did not replay the exact response: %d %s", replayed.Code, replayed.Body)
	}
	checkError(t, gameCall(signedIn, http.MethodPost, collection+"?other=true", key, string(body)),
		409, "IDEMPOTENCY_CONFLICT")

	item := collection + "/" + detail.Game.ID
	t.Run("expiry during membership verification prevents reading a draft", func(t *testing.T) {
		start := clock
		defer func() { adapter.onCheck = nil; clock = start }()
		adapter.onCheck = func(int64) { clock = start.Add(time.Hour) }
		checkError(t, gameCall(signedIn, http.MethodGet, item, "", ""), 401, "SESSION_EXPIRED")
	})
	read := gameCall(signedIn, http.MethodGet, item, "", "")
	if read.Code != http.StatusOK || read.Body.String() != created.Body.String() {
		t.Fatalf("saved draft differs from creation response: %d %s", read.Code, read.Body)
	}
	patch := `{"expectedVersion":1,"fields":{"note":"Проверить бронь"}}`
	edited := gameCall(signedIn, http.MethodPatch, item, uuid.NewString(), patch)
	if edited.Code != http.StatusOK || json.Unmarshal(edited.Body.Bytes(), &detail) != nil ||
		detail.Game.Version != 2 || detail.Game.Note == nil || *detail.Game.Note != "Проверить бронь" {
		t.Fatalf("invalid result of editGame: %d %s", edited.Code, edited.Body)
	}
	checkError(t, gameCall(signedIn, http.MethodPatch, item, uuid.NewString(), patch), 409, "VERSION_CONFLICT")
	foreign := "/api/v1/teams/" + testutil.Bridges + "/games/" + detail.Game.ID
	checkError(t, gameCall(signedIn, http.MethodGet, foreign, "", ""), 404, "NOT_FOUND")
	if logout := signedIn.call(logoutPath, uuid.NewString(), ""); logout.Code != http.StatusNoContent {
		t.Fatalf("logout failed: %d", logout.Code)
	}
	checkError(t, gameCall(signedIn, http.MethodPost, collection, key, string(body)), 401, "SESSION_EXPIRED")
}

func gameCall(c client, method, path, key, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if c.cookie != nil {
		req.AddCookie(c.cookie)
	}
	if c.csrf != "" {
		req.Header.Set("X-CSRF-Token", c.csrf)
	}
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	rec := httptest.NewRecorder()
	c.ServeHTTP(rec, req)
	return rec
}
