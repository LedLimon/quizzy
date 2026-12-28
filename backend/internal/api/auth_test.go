package api_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"log"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/LedLimon/quizzy/backend/internal/api"
	"github.com/LedLimon/quizzy/backend/internal/identity"
	"github.com/LedLimon/quizzy/backend/internal/storage"
	"github.com/LedLimon/quizzy/backend/internal/teams"
	"github.com/LedLimon/quizzy/backend/internal/testutil"
	"github.com/LedLimon/quizzy/backend/migrations"
)

const (
	testToken  = testutil.BotToken
	dima       = `{"id":5000000003,"first_name":"Дима"}`
	newcomer   = `{"id":5000000099,"first_name":"Новичок","username":"newbie"}`
	loginPath  = "/api/v1/auth/telegram"
	logoutPath = "/api/v1/auth/logout"
	mePath     = "/api/v1/me"
)

type membership struct {
	offline, newcomerAllowed bool
	onCheck                  func(int64)
}

func (m *membership) IsMember(_ context.Context, chatID, userID int64) (bool, error) {
	if m.onCheck != nil {
		m.onCheck(chatID)
	}
	if m.offline {
		return false, errors.New("sensitive network failure: " + testToken)
	}
	return userID == testutil.DimaTelegram || userID == 5000000099 && chatID == -1000000000001 && m.newcomerAllowed, nil
}

func signed(user, team string, date time.Time) string {
	return testutil.SignedLaunch(user, team, date)
}

type client struct {
	http.Handler
	cookie *http.Cookie
	csrf   string
}

func (c client) call(path, key, raw string) *httptest.ResponseRecorder {
	method := "POST"
	var body []byte
	if raw != "" {
		body, _ = json.Marshal(map[string]string{"initData": raw})
	}
	if path == mePath {
		method = "GET"
	}
	r := httptest.NewRequest(method, path, bytes.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	if key != "" {
		r.Header.Set("Idempotency-Key", key)
	}
	if c.cookie != nil {
		r.AddCookie(c.cookie)
	}
	if c.csrf != "" {
		r.Header.Set("X-CSRF-Token", c.csrf)
	}
	rec := httptest.NewRecorder()
	c.ServeHTTP(rec, r)
	return rec
}

func (c client) login(t *testing.T, key, raw string, expires time.Time) client {
	t.Helper()
	rec := c.call(loginPath, key, raw)
	cookies := rec.Result().Cookies()
	if rec.Code != 200 || len(cookies) != 1 {
		t.Fatalf("login status=%d cookies=%d", rec.Code, len(cookies))
	}
	c.cookie = cookies[0]
	if c.cookie.Name != "quizzy_session" || !c.cookie.HttpOnly || !c.cookie.Secure || c.cookie.Path != "/api/v1" ||
		c.cookie.Value == "" || !c.cookie.Expires.Equal(expires) || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("unsafe session cookie or caching")
	}
	var data map[string]string
	if json.Unmarshal(rec.Body.Bytes(), &data) != nil || len(data) != 2 || data["expiresAt"] != expires.Format(time.RFC3339) ||
		data["csrfToken"] == "" || strings.Contains(rec.Body.String(), c.cookie.Value) {
		t.Fatal("incorrect Session representation")
	}
	c.csrf = data["csrfToken"]
	return c
}

func checkError(t *testing.T, rec *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	var data struct {
		Code      string `json:"code"`
		RequestID string `json:"requestId"`
		Message   string `json:"message"`
		Fields    []any  `json:"fieldErrors"`
	}
	decoder := json.NewDecoder(bytes.NewReader(rec.Body.Bytes()))
	decoder.DisallowUnknownFields()
	if rec.Code != status || decoder.Decode(&data) != nil || data.Code != code || data.Message == "" ||
		data.Fields == nil || len(data.Fields) != 0 || data.RequestID == "" || rec.Header().Get("Set-Cookie") != "" {
		t.Fatalf("expected %d %s, got status %d", status, code, rec.Code)
	}
	rejectSecrets(t, rec.Body.String())
}

func TestInternalErrorRedaction(t *testing.T) {
	var log bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&log, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	rec := httptest.NewRecorder()
	api.WriteError(rec, &pgconn.PgError{Code: "40P01", Message: testToken, Detail: testutil.Dima})
	checkError(t, rec, 500, "INTERNAL_ERROR")
	var body struct{ RequestID string }
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	rejectSecrets(t, log.String())
	if !strings.Contains(log.String(), body.RequestID) || !strings.Contains(log.String(), "postgres/40P01") {
		t.Fatal("expected sanitized cause and the same request ID in the log")
	}
}

func rejectSecrets(t *testing.T, data string, additional ...string) {
	t.Helper()
	for _, v := range append(additional, testToken, "synthetic-query", "Север", "Мосты", "Дима", "5000000003", testutil.North, testutil.Dima, "sensitive network failure") {
		if v != "" && strings.Contains(data, v) {
			t.Fatal("private data exposed")
		}
	}
}

func TestAuth(t *testing.T) {
	ctx := t.Context()
	pool, err := storage.Open(ctx, testutil.Postgres(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	db := stdlib.OpenDBFromPool(pool)
	defer db.Close()
	provider, err := goose.NewProvider(goose.DialectPostgres, db, migrations.Files)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = provider.UpTo(ctx, 9); err != nil {
		t.Fatal(err)
	}
	testutil.TwoTeams(t, pool)
	// A live cookie from before migration 10 must not survive the change to bot-scoped lookups.
	const legacyCookie = "synthetic-v9-cookie"
	legacyHash := sha256.Sum256([]byte(legacyCookie))
	if _, err = pool.Exec(ctx, `
		INSERT INTO app_session(token_hash, user_id, login_key, expires_at)
		VALUES ($1, $2, gen_random_uuid(), '2026-01-05 13:00:00+00')`, legacyHash[:], testutil.Dima); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err = storage.Migrate(ctx, pool); err != nil {
			t.Fatal(err)
		}
	}
	var legacy bool
	if err := pool.QueryRow(ctx, "SELECT launch_hash IS NULL FROM app_session WHERE token_hash = $1", legacyHash[:]).Scan(&legacy); err != nil || !legacy {
		t.Fatalf("migration changed the legacy session: %v", err)
	}

	var logs bytes.Buffer
	oldLogger, oldOutput := slog.Default(), log.Writer()
	defer func() { slog.SetDefault(oldLogger); log.SetOutput(oldOutput) }()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	log.SetOutput(&logs)
	clock := time.Date(2026, 1, 5, 12, 0, 0, 0, time.UTC)
	now := func() time.Time { return clock }
	adapter := &membership{}
	access := teams.Access{Pool: pool, Now: now, Members: adapter}
	sessions := identity.Sessions{Pool: pool, Teams: access, BotToken: testToken, Now: now}
	mux := http.NewServeMux()
	api.RegisterAuth(mux, sessions)
	anon := client{Handler: mux}
	raw := signed(dima, "north", clock)
	expires := clock.Add(time.Hour)
	key := uuid.NewString()

	t.Run("reject invalid input before creating a session", func(t *testing.T) {
		checkError(t, anon.call(mePath, "", ""), 401, "SESSION_EXPIRED")
		legacy := client{Handler: mux, cookie: &http.Cookie{Name: "quizzy_session", Value: legacyCookie}}
		checkError(t, legacy.call(mePath, "", ""), 401, "SESSION_EXPIRED")
		checkError(t, anon.call(loginPath, "", raw), 422, "VALIDATION_ERROR")
		checkError(t, anon.call(loginPath, "bad", raw), 422, "VALIDATION_ERROR")
		for _, origin := range []string{"", "https://foreign.example"} {
			data := map[string]any{"initData": raw}
			if origin == "" {
				data["isAdmin"], data["userId"] = true, testutil.Eva
			}
			body, err := json.Marshal(data)
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest("POST", loginPath, bytes.NewReader(body))
			req.Header.Set("Origin", origin)
			req.Header.Set("Idempotency-Key", key)
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			checkError(t, rec, 422, "VALIDATION_ERROR")
		}
		for _, v := range []string{
			strings.Replace(raw, "5000000003", "5000000004", 1), raw + "&user=other", "auth_date=%zz",
			signed("", "", clock), signed(`{"first_name":"X"}`, "", clock),
			signed(dima, "", clock.Add(-301*time.Second)), signed(dima, "", clock.Add(31*time.Second)),
		} {
			checkError(t, anon.call(loginPath, key, v), 401, "INVALID_INIT_DATA")
		}
		var count int
		if err := pool.QueryRow(ctx, "SELECT count(*) FROM app_session WHERE token_hash <> $1", legacyHash[:]).Scan(&count); err != nil || count != 0 {
			t.Fatal("session created on rejection")
		}
	})
	first := anon.login(t, key, raw, expires)
	t.Run("a different or unconfigured bot cannot read the session", func(t *testing.T) {
		for _, token := range []string{"", "another-test-bot"} {
			other := sessions
			other.BotToken = token
			handler := http.NewServeMux()
			api.RegisterAuth(handler, other)
			c := first
			c.Handler = handler
			checkError(t, c.call(mePath, "", ""), 401, "SESSION_EXPIRED")
		}
	})
	t.Run("logout during membership verification suppresses the profile", func(t *testing.T) {
		c := anon.login(t, uuid.NewString(), signed(dima, "", clock.Add(-time.Second)), expires)
		adapter.onCheck = func(int64) {
			adapter.onCheck = nil
			if c.call(logoutPath, uuid.NewString(), "").Code != 204 {
				t.Fatal("logout failed")
			}
		}
		defer func() { adapter.onCheck = nil }()
		checkError(t, c.call(mePath, "", ""), 401, "SESSION_EXPIRED")
	})
	t.Run("expiration during membership verification suppresses the profile", func(t *testing.T) {
		start := clock
		defer func() { adapter.onCheck = nil; clock = start }()
		adapter.onCheck = func(int64) { clock = expires }
		checkError(t, first.call(mePath, "", ""), 401, "SESSION_EXPIRED")
	})
	t.Run("team and role failures match the API", func(t *testing.T) {
		// Exercise the shared guard without adding a public team endpoint.
		mux.HandleFunc("POST /check/{team}", api.WithSession(sessions, func(w http.ResponseWriter, r *http.Request, actor identity.Actor) {
			if _, err := access.RequireAccess(r.Context(), r.PathValue("team"), actor.UserID, teams.ManageTeam); err != nil {
				api.WriteError(w, err)
				return
			}
			w.WriteHeader(204)
		}))
		const north = "/check/" + testutil.North
		const bridges = "/check/" + testutil.Bridges
		eva := anon.login(t, uuid.NewString(), signed(`{"id":5000000004,"first_name":"Ева"}`, "", clock), expires)
		checkError(t, eva.call(north, "", ""), 404, "NOT_FOUND")
		checkError(t, first.call(bridges+"?userId="+testutil.Eva+"&isAdmin=true", "", ""), 403, "ROLE_REQUIRED")
		checkError(t, anon.call(north, "", ""), 401, "SESSION_EXPIRED")
		forged := first
		forged.csrf = eva.csrf
		checkError(t, forged.call(north, "", ""), 403, "INVALID_CSRF")
		if first.call(north, "", "").Code != 204 {
			t.Fatal("captain denied in own team")
		}
		adapter.offline = true
		rec := first.call(north, "", "")
		adapter.offline = false
		checkError(t, rec, 503, "MEMBERSHIP_UNAVAILABLE")
	})
	t.Run("concurrent retries create one session", func(t *testing.T) {
		key := uuid.NewString()
		var replies [4]*httptest.ResponseRecorder
		var wg sync.WaitGroup
		for i := range replies {
			wg.Go(func() { replies[i] = anon.call(loginPath, key, raw) })
		}
		wg.Wait()
		for _, rec := range replies {
			if rec.Code != 200 || rec.Header().Get("Set-Cookie") != replies[0].Header().Get("Set-Cookie") ||
				rec.Body.String() != replies[0].Body.String() {
				t.Fatalf("different responses on concurrent retry, status %d", rec.Code)
			}
		}
		var count int
		if err := pool.QueryRow(ctx, "SELECT count(*) FROM app_session WHERE login_key=$1", key).Scan(&count); err != nil || count != 1 {
			t.Fatal("expected exactly one session")
		}
	})
	t.Run("exact me.json, missing membership service and recovery", func(t *testing.T) {
		expected, err := os.ReadFile("../../../contracts/examples/me.json")
		if err != nil {
			t.Fatal(err)
		}
		var want any
		if err = json.Unmarshal(expected, &want); err != nil {
			t.Fatal(err)
		}
		checkMe := func() {
			t.Helper()
			rec := first.call(mePath, "", "")
			var got any
			if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &got) != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("GET /me differs from contract, status %d", rec.Code)
			}
		}
		checkMe()
		adapter.offline = true
		rec := first.call(mePath, "", "")
		adapter.offline = false
		checkError(t, rec, 503, "MEMBERSHIP_UNAVAILABLE")
		rejectSecrets(t, rec.Body.String(), first.cookie.Value, first.csrf, raw)
		checkMe()
	})
	t.Run("start context requires independent verification", func(t *testing.T) {
		link := signed(newcomer, "north", clock)
		adapter.offline = true
		checkError(t, anon.call(loginPath, uuid.NewString(), link), 503, "MEMBERSHIP_UNAVAILABLE")
		adapter.offline = false
		outsider := anon.login(t, uuid.NewString(), link, expires)
		rec := outsider.call(mePath, "", "")
		var p identity.Profile
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &p) != nil || p.SuggestedTeamID != nil ||
			p.Teams == nil || len(p.Teams) != 0 || strings.Contains(rec.Body.String(), testutil.North) {
			t.Fatal("foreign link granted access")
		}
		adapter.newcomerAllowed = true
		member := anon.login(t, uuid.NewString(), link, expires)
		rec = member.call(mePath, "", "")
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &p) != nil || p.SuggestedTeamID == nil ||
			*p.SuggestedTeamID != testutil.North || len(p.Teams) != 1 || p.Teams[0].Role != "PLAYER" {
			t.Fatal("first confirmed visit must create a player")
		}
		if _, err := pool.Exec(ctx, "UPDATE team_member SET role='ADMIN', version=version+1 WHERE id=$1", p.Teams[0].MemberID); err != nil {
			t.Fatal(err)
		}
		rec = member.call(mePath, "", "")
		if json.Unmarshal(rec.Body.Bytes(), &p) != nil || len(p.Teams) != 1 || !p.Teams[0].CanChangeRoles {
			t.Fatal("a session must not freeze permissions")
		}
		// Departure may first be observed at the next login, before GET /me.
		adapter.newcomerAllowed = false
		anon.login(t, uuid.NewString(), link, expires)
		adapter.newcomerAllowed = true
		rejoined := anon.login(t, uuid.NewString(), link, expires)
		rec = rejoined.call(mePath, "", "")
		if json.Unmarshal(rec.Body.Bytes(), &p) != nil || len(p.Teams) != 1 || p.Teams[0].Role != "PLAYER" {
			t.Fatal("rejoin restored administrator privileges")
		}
		adapter.newcomerAllowed = false
		rec = member.call(mePath, "", "")
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &p) != nil || p.SuggestedTeamID != nil || len(p.Teams) != 0 {
			t.Fatal("stale suggestion after departure")
		}
	})
	t.Run("operation replay, CSRF and revocation", func(t *testing.T) {
		again := anon.login(t, key, raw, expires)
		if again.cookie.Value != first.cookie.Value || again.csrf != first.csrf {
			t.Fatal("credentials changed on retry")
		}
		checkError(t, anon.call(loginPath, key, signed(dima, "bridges", clock)), 409, "IDEMPOTENCY_CONFLICT")
		checkError(t, anon.call(loginPath+"?q=1", key, raw), 409, "IDEMPOTENCY_CONFLICT")
		second := anon.login(t, uuid.NewString(), raw, expires)
		logout := uuid.NewString()
		for _, csrf := range []string{"", second.csrf} {
			invalid := first
			invalid.csrf = csrf
			checkError(t, invalid.call(logoutPath, logout, ""), 403, "INVALID_CSRF")
		}
		for _, scenario := range []string{"foreign origin", "duplicate token", "duplicate cookie"} {
			r := httptest.NewRequest("POST", logoutPath, nil)
			r.AddCookie(first.cookie)
			r.Header.Set("X-CSRF-Token", first.csrf)
			r.Header.Set("Idempotency-Key", logout)
			status, code := 403, "INVALID_CSRF"
			switch scenario {
			case "foreign origin":
				r.Header.Set("Origin", "https://foreign.example")
			case "duplicate token":
				r.Header.Add("X-CSRF-Token", second.csrf)
			case "duplicate cookie":
				r.AddCookie(second.cookie)
				status, code = 401, "SESSION_EXPIRED"
			}
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, r)
			checkError(t, rec, status, code)
		}
		if first.call(mePath, "", "").Code != 200 {
			t.Fatal("invalid CSRF revoked session")
		}
		for range 2 {
			rec := first.call(logoutPath, logout, "")
			cookies := rec.Result().Cookies()
			if rec.Code != 204 || rec.Body.Len() != 0 || len(cookies) != 1 || cookies[0].MaxAge >= 0 {
				t.Fatalf("logout status %d", rec.Code)
			}
		}
		checkError(t, first.call(logoutPath+"?q=1", logout, ""), 409, "IDEMPOTENCY_CONFLICT")
		checkError(t, second.call(logoutPath, logout, ""), 409, "IDEMPOTENCY_CONFLICT")
		checkError(t, first.call(mePath, "", ""), 401, "SESSION_EXPIRED")
		checkError(t, anon.call(loginPath, key, raw), 401, "SESSION_EXPIRED")
		// The original signed launch is spent even with a new operation ID
		// and an equivalent URL encoding. An independent session stays valid.
		adapter.offline = true
		spent := anon.call(loginPath, uuid.NewString(), raw)
		adapter.offline = false
		checkError(t, spent, 401, "SESSION_EXPIRED")
		checkError(t, anon.call(loginPath, uuid.NewString(), strings.Replace(raw, "north", "%6Eorth", 1)), 401, "SESSION_EXPIRED")
		anon.login(t, uuid.NewString(), signed(dima, "north", clock.Add(time.Second)), expires)
		if second.call(mePath, "", "").Code != 200 {
			t.Fatal("other session revoked")
		}
		clock = expires
		checkError(t, second.call(mePath, "", ""), 401, "SESSION_EXPIRED")
		fresh := anon.login(t, uuid.NewString(), signed(dima, "", clock), clock.Add(time.Hour))
		if fresh.call(mePath, "", "").Code != 200 {
			t.Fatal("could not sign in again")
		}
	})
	rejectSecrets(t, logs.String(), first.cookie.Value, first.csrf, raw)
}
