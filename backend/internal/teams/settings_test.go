package teams_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/LedLimon/quizzy/backend/internal/api"
	"github.com/LedLimon/quizzy/backend/internal/app"
	"github.com/LedLimon/quizzy/backend/internal/config"
	"github.com/LedLimon/quizzy/backend/internal/games"
	"github.com/LedLimon/quizzy/backend/internal/identity"
	"github.com/LedLimon/quizzy/backend/internal/storage"
	"github.com/LedLimon/quizzy/backend/internal/teams"
	"github.com/LedLimon/quizzy/backend/internal/testutil"
)

func TestTeamSettingsRoutes(t *testing.T) {
	mux := app.New(nil, config.Config{}, time.Now)
	for _, route := range []struct{ method, path string }{
		{"GET", "members"}, {"PATCH", "members/" + testutil.Dima},
		{"GET", "settings"}, {"PATCH", "settings"},
		{"GET", "templates"}, {"PUT", "templates/classic"},
	} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(route.method, "/api/v1/teams/"+testutil.North+"/"+route.path, nil))
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s %s: got %d, want authenticated route", route.method, route.path, rec.Code)
		}
	}
}

const (
	north       = "/api/v1/teams/" + testutil.North + "/"
	bridges     = "/api/v1/teams/" + testutil.Bridges + "/"
	northDima   = "00000000-0000-4000-8000-000000000021"
	bridgesDima = "00000000-0000-4000-8000-000000000022"
)

type membershipCheck struct{ during func() }

func (c *membershipCheck) IsMember(context.Context, int64, int64) (bool, error) {
	if c.during != nil {
		c.during()
	}
	return true, nil
}

type client struct {
	http.Handler
	session identity.Session
}

func (c client) request(method, path, key, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.AddCookie(&http.Cookie{Name: "quizzy_session", Value: c.session.Token})
	r.Header.Set("X-CSRF-Token", c.session.CSRF)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Idempotency-Key", key)
	rec := httptest.NewRecorder()
	c.ServeHTTP(rec, r)
	return rec
}

func (c client) call(t *testing.T, method, path, body string, status int, code string) string {
	t.Helper()
	rec := c.request(method, path, uuid.NewString(), body)
	checkResponse(t, rec, status, code)
	return rec.Body.String()
}

func checkResponse(t *testing.T, rec *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	var result struct{ Code string }
	if rec.Code != status || rec.Header().Get("Cache-Control") != "no-store" || json.Unmarshal(rec.Body.Bytes(), &result) != nil || result.Code != code {
		t.Fatalf("want %d %s, got %d %s", status, code, rec.Code, rec.Body)
	}
}

func decode[T any](t *testing.T, body string) T {
	t.Helper()
	var value T
	decoder := json.NewDecoder(strings.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&value); err != nil {
		t.Fatal(err)
	}
	return value
}

type fixture struct {
	pool             *pgxpool.Pool
	checker          *membershipCheck
	sessions         identity.Sessions
	dima, admin, eva client
}

func setup(t *testing.T) fixture {
	t.Helper()
	return setupAt(t, time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC))
}

func setupAt(t *testing.T, at time.Time) fixture {
	t.Helper()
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
	now := func() time.Time { return at }
	checker := &membershipCheck{}
	access := teams.Access{Pool: pool, Members: checker, Now: now}
	sessions := identity.Sessions{Pool: pool, Teams: access, Now: now, BotToken: testutil.BotToken}
	mux := http.NewServeMux()
	api.RegisterManagement(mux, sessions)
	api.RegisterGames(mux, sessions, games.Service{Pool: pool, Access: access})
	login := func(id int64) client {
		user := fmt.Sprintf(`{"id":%d,"first_name":"Тест"}`, id)
		session, err := sessions.Login(ctx, testutil.SignedLaunch(user, "", now()), uuid.NewString(), "/api/v1/auth/telegram")
		if err != nil {
			t.Fatal(err)
		}
		return client{Handler: mux, session: session}
	}
	return fixture{pool: pool, checker: checker, sessions: sessions, dima: login(testutil.DimaTelegram), admin: login(5000000005), eva: login(5000000004)}
}

func (f fixture) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := f.pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func (f fixture) scalar(t *testing.T, sql string, args ...any) string {
	t.Helper()
	var value string
	if err := f.pool.QueryRow(t.Context(), sql, args...).Scan(&value); err != nil {
		t.Fatal(err)
	}
	return value
}

func TestTeamSettingsAccess(t *testing.T) {
	f := setup(t)
	dima, admin := f.dima, f.admin
	adminID := f.scalar(t, "SELECT id FROM team_member WHERE team_id=$1 AND role='ADMIN'", testutil.North)
	f.exec(t, "UPDATE team_member SET active=false WHERE team_id=$1 AND display_name='Петя'", testutil.North)
	for _, path := range []string{"members", "settings", "templates"} {
		dima.call(t, "GET", north+path, "", 200, "")
		dima.call(t, "GET", bridges+path, "", 403, "ROLE_REQUIRED")
		f.eva.call(t, "GET", north+path, "", 404, "NOT_FOUND")
	}
	list := decode[struct{ Items []teams.Member }](t, dima.call(t, "GET", north+"members", "", 200, ""))
	if len(list.Items) != 11 {
		t.Fatalf("expected 11 active members, got %d", len(list.Items))
	}
	for _, member := range list.Items {
		if member.DisplayName == "Петя" || member.Role == "" || member.Version != 1 || member.MemberID == bridgesDima {
			t.Fatalf("bad member: %+v", member)
		}
	}
	const demote = `{"role":"PLAYER","expectedVersion":1}`
	const promote = `{"role":"ADMIN","expectedVersion":1}`
	roles := north + "members/"
	dima.call(t, "PATCH", roles+northDima, promote, 403, "ROLE_REQUIRED")
	admin.call(t, "PATCH", roles+bridgesDima, promote, 404, "NOT_FOUND")
	admin.call(t, "PATCH", roles+adminID, demote, 409, "LAST_ADMIN")
	admin.call(t, "PATCH", roles+northDima, `{"expectedVersion":1,"role":"OWNER"}`, 422, "VALIDATION_ERROR")
	noCSRF := admin
	noCSRF.session.CSRF = ""
	noCSRF.call(t, "PATCH", roles+northDima, promote, 403, "INVALID_CSRF")
	checkResponse(t, admin.request("PATCH", roles+northDima, "", promote), 422, "VALIDATION_ERROR")
	key := uuid.NewString()
	first := admin.request("PATCH", roles+northDima, key, promote)
	checkResponse(t, first, 200, "")
	changed := decode[teams.Member](t, first.Body.String())
	if changed.Version != 2 || changed.Role != "ADMIN" || changed.MemberID != northDima {
		t.Fatal(changed)
	}
	replay := admin.request("PATCH", roles+northDima, key, `{ "expectedVersion":1, "role":"ADMIN" }`)
	if replay.Body.String() != first.Body.String() {
		t.Fatal("role retry did not replay the result")
	}
	checkResponse(t, admin.request("PATCH", roles+adminID, key, promote), 409, "IDEMPOTENCY_CONFLICT")
	admin.call(t, "PATCH", roles+northDima, demote, 409, "VERSION_CONFLICT")
	dima.call(t, "GET", bridges+"settings", "", 403, "ROLE_REQUIRED")

	t.Run("simultaneous self demotions leave one admin", func(t *testing.T) {
		responses := make(chan *httptest.ResponseRecorder, 2)
		start := make(chan struct{})
		go func() { <-start; responses <- admin.request("PATCH", roles+adminID, uuid.NewString(), demote) }()
		go func() {
			<-start
			responses <- dima.request("PATCH", roles+northDima, uuid.NewString(), `{"expectedVersion":2,"role":"PLAYER"}`)
		}()
		close(start)
		a, b := <-responses, <-responses
		if a.Code != 200 {
			a, b = b, a
		}
		checkResponse(t, a, 200, "")
		checkResponse(t, b, 409, "LAST_ADMIN")
		if f.scalar(t, "SELECT count(*)::text FROM team_member WHERE team_id=$1 AND role='ADMIN' AND active", testutil.North) != "1" ||
			f.scalar(t, "SELECT count(*)::text FROM audit_log WHERE team_id=$1 AND action='ROLE_CHANGED'", testutil.North) != "2" {
			t.Fatal("incorrect admin count or duplicate audit")
		}
	})

	t.Run("assigned captain loses the member picker upon transfer", func(t *testing.T) {
		game := f.scalar(t, `INSERT INTO game(team_id,captain_id,title,starts_at,time_zone,details,min_to_book,capacity,waitlist_enabled,reminders,status)
   VALUES($1,$2,'Quiz',now()+interval '1 day','UTC','{}',4,8,true,'{}','PUBLISHED') RETURNING id`, testutil.Bridges, bridgesDima)
		path := "members?gameId=" + game
		body := dima.call(t, "GET", bridges+path, "", 200, "")
		var choices struct{ Items []map[string]string }
		if json.Unmarshal([]byte(body), &choices) != nil || len(choices.Items) != 10 {
			t.Fatal(body)
		}
		for _, item := range choices.Items {
			if len(item) != 2 || item["memberId"] == "" || item["displayName"] == "" {
				t.Fatal("picker leaked privileges")
			}
		}
		dima.call(t, "GET", north+path, "", 404, "NOT_FOUND")
		dima.call(t, "GET", bridges+path+"&gameId="+game, "", 422, "VALIDATION_ERROR")
		dima.call(t, "GET", bridges+"templates", "", 403, "ROLE_REQUIRED")
		f.exec(t, "UPDATE game SET captain_id=NULL WHERE id=$1", game)
		dima.call(t, "GET", bridges+path, "", 403, "ROLE_REQUIRED")
	})
}

const customDefaults = `{"minToBook":3,"capacity":7,"waitlistEnabled":false,"deadlineMinutesBeforeStart":120,
 "reminders":{"localTime":null,"dayBefore":true,"twoHoursBefore":true},"showPrice":false,"showAddress":true}`

func TestTeamSettingsVersions(t *testing.T) {
	f := setup(t)
	const path = north + "settings"
	s := decode[teams.Settings](t, f.dima.call(t, "GET", path, "", 200, ""))
	if s.City != "Санкт-Петербург" || s.TimeZone != "Europe/Moscow" || s.Version != 1 || s.Defaults.MinToBook != 4 || s.Defaults.Capacity != 8 ||
		!s.Defaults.WaitlistEnabled || s.Defaults.Reminders.LocalTime == nil || *s.Defaults.Reminders.LocalTime != "12:00" ||
		!s.Defaults.ShowAddress || !s.Defaults.ShowPrice || s.Providers == nil || s.FavoriteLeagues == nil || s.FavoriteOrganizers == nil ||
		s.Pin.Status != "PENDING" || !s.Pin.CanPin || s.Pin.LastSuccessAt != nil || s.Pin.RenderedRevision != nil {
		t.Fatalf("bad initial settings: %+v", s)
	}
	for _, part := range []string{
		`"timeZone":"Local"`, `"timeZone":"unknown/zone"`, `"city":" "`, `"providers":null`, `"favoriteLeagues":[null]`,
		`"defaults":{"capacity":6}`, `"disconnect":false`, `"disconnect":true,"city":"Москва"`,
		`"applyToPublished":true`, `"gameIds":[]`, `"userId":"admin"`, `"City":"Москва"`,
		`"defaults":` + strings.Replace(customDefaults, `"capacity":7`, `"capacity":2`, 1),
		`"defaults":` + strings.Replace(customDefaults, `"localTime":null`, `"localTime":"9:00"`, 1),
		`"defaults":` + strings.Replace(customDefaults, `"localTime":null,`, "", 1),
		`"defaults":` + strings.Replace(customDefaults, `"showAddress":true`, `"showAddress":null`, 1),
		`"defaults":` + strings.Replace(customDefaults, "120", "0", 1),
	} {
		f.admin.call(t, "PATCH", path, `{"expectedVersion":1,`+part+`}`, 422, "VALIDATION_ERROR")
	}
	f.exec(t, "UPDATE team SET schedule_revision=2 WHERE id=$1", testutil.North)
	f.exec(t, `WITH jobs AS (
		INSERT INTO delivery_job(team_id,kind,dedupe_key,payload,status,last_error,attempts,message_id) VALUES
		($1,'REFRESH_PIN','old','{"revision":1}','SENT',NULL,1,53),
		($1,'REFRESH_PIN','new','{"revision":2}','FAILED','private',1,NULL)
		RETURNING id, team_id)
		INSERT INTO delivery_attempt(job_id, attempt, chat_id)
		SELECT j.id, 1, t.chat_id FROM jobs j JOIN team t ON t.id=j.team_id`, testutil.North)
	body := `{"expectedVersion":1,"city":"Екатеринбург","timeZone":"Asia/Yekaterinburg","providers":["club60","findquiz"],
  "favoriteOrganizers":["Клуб"],"favoriteLeagues":["Б"],"defaults":` + customDefaults + `}`
	key := uuid.NewString()
	first := f.dima.request("PATCH", path, key, body)
	checkResponse(t, first, 200, "")
	read := f.admin.call(t, "GET", path, "", 200, "")
	if read != first.Body.String() {
		t.Fatalf("settings did not round-trip: %s vs %s", first.Body, read)
	}
	s = decode[teams.Settings](t, read)
	if s.Version != 2 || s.City != "Екатеринбург" || s.TimeZone != "Asia/Yekaterinburg" || strings.Join(s.Providers, ",") != "club60,findquiz" ||
		strings.Join(s.FavoriteOrganizers, "") != "Клуб" || strings.Join(s.FavoriteLeagues, "") != "Б" || s.Defaults.Capacity != 7 ||
		s.Defaults.WaitlistEnabled || s.Defaults.Reminders.LocalTime != nil || !s.Defaults.Reminders.DayBefore || s.Defaults.ShowPrice ||
		s.Pin.Status != "FAILED" || s.Pin.ScheduleRevision != 2 || s.Pin.RenderedRevision == nil || *s.Pin.RenderedRevision != 1 || s.Pin.LastSuccessAt == nil {
		t.Fatal(read)
	}
	f.admin.call(t, "PATCH", path, body, 409, "VERSION_CONFLICT")
	f.dima.call(t, "PATCH", path, `{"expectedVersion":2,"disconnect":true}`, 403, "ROLE_REQUIRED")
	f.admin.call(t, "PATCH", path, `{"expectedVersion":1,"disconnect":true}`, 409, "VERSION_CONFLICT")
	f.admin.call(t, "PATCH", path, `{"expectedVersion":2,"providers":[]}`, 200, "")
	s = decode[teams.Settings](t, f.dima.call(t, "GET", path, "", 200, ""))
	if s.Version != 3 || s.Providers == nil || len(s.Providers) != 0 || s.Defaults.MinToBook != 3 || s.City != "Екатеринбург" {
		t.Fatal(s)
	}
	if replay := f.dima.request("PATCH", path, key, body); replay.Body.String() != read {
		t.Fatal("retry lost the original response")
	}
	checkResponse(t, f.dima.request("PATCH", path+"?x=1", key, body), 409, "IDEMPOTENCY_CONFLICT")
	checkResponse(t, f.dima.request("PATCH", path, key, `{"expectedVersion":3,"city":"Ереван"}`), 409, "IDEMPOTENCY_CONFLICT")
	f.checker.during = func() {
		if err := f.sessions.Logout(t.Context(), f.dima.session.Token, uuid.NewString(), "/api/v1/auth/logout"); err != nil {
			t.Fatal(err)
		}
	}
	f.dima.call(t, "PATCH", path, `{"expectedVersion":3,"city":"Москва"}`, 401, "SESSION_EXPIRED")
	f.checker.during = nil

	f.admin.call(t, "PATCH", path, `{"expectedVersion":3,"disconnect":true}`, 200, "")
	f.admin.call(t, "GET", path, "", 404, "NOT_FOUND")
	f.eva.call(t, "GET", bridges+"settings", "", 200, "")
	if err := pgx.BeginFunc(t.Context(), f.pool, func(tx pgx.Tx) error {
		return teams.BotRights(t.Context(), tx, -1000000000001, time.Now().Unix(), 399, true)
	}); err != nil {
		t.Fatal(err)
	}
	if f.scalar(t, `SELECT status||':'||bot_can_deliver::text FROM team WHERE id=$1`, testutil.North) != "DISCONNECTED:false" ||
		f.scalar(t, `SELECT count(*)::text FROM audit_log WHERE actor_id=$1 AND team_id=$2 AND action='TEAM_DISCONNECTED'`,
			"00000000-0000-4000-8000-000000000005", testutil.North) != "1" {
		t.Fatal("disconnection not durable or not audited")
	}
}

func TestTeamSettingsTemplates(t *testing.T) {
	f := setup(t)
	const path = north + "templates/classic"
	const draft = `{"title":"Вечер","startsAt":"2026-12-25T18:00:00Z"}`
	create := func(fields string, template bool) games.Detail {
		t.Helper()
		key := ""
		if template {
			key = `"templateKey":"classic",`
		}
		body := `{` + key + `"joinCreator":false,"fields":` + fields + `}`
		return decode[games.Detail](t, f.dima.call(t, "POST", north+"games", body, 201, ""))
	}
	global := create(draft, false)
	if global.Game.MinToBook != 4 || global.Game.Roster.Capacity != 8 || !global.Game.WaitlistEnabled {
		t.Fatal(global)
	}
	f.dima.call(t, "PATCH", north+"settings", `{"expectedVersion":1,"timeZone":"Asia/Yekaterinburg","defaults":`+customDefaults+`}`, 200, "")
	local := create(draft, false)
	if local.Game.MinToBook != 3 || local.Game.Roster.Capacity != 7 || local.Game.WaitlistEnabled || local.Game.TimeZone != "Asia/Yekaterinburg" ||
		local.Management.BookingDeadlineAt == nil || !local.Management.BookingDeadlineAt.Equal(local.Game.Conditions.StartsAt.Add(-2*time.Hour)) {
		t.Fatal("draft did not inherit team defaults")
	}
	if got := f.dima.call(t, "GET", north+"templates", "", 200, ""); strings.TrimSpace(got) != `{"items":[]}` {
		t.Fatal(got)
	}
	captain := f.scalar(t, "SELECT id FROM team_member WHERE team_id=$1 AND display_name='Юля'", testutil.North)
	const seriesDefaults = `{"minToBook":5,"capacity":9,"waitlistEnabled":true,"deadlineMinutesBeforeStart":null,
 "reminders":{"localTime":"09:20","dayBefore":false,"twoHoursBefore":true},"showPrice":true,"showAddress":false}`
	body := `{"expectedVersion":0,"organizer":"Команда","series":"Серия","league":null,"favorite":true,
  "captainId":"` + captain + `","defaults":` + seriesDefaults + `}`
	f.dima.call(t, "PUT", path, strings.Replace(body, captain, bridgesDima, 1), 404, "NOT_FOUND")
	f.dima.call(t, "PUT", path, strings.Replace(body, `"league":null,`, "", 1), 422, "VALIDATION_ERROR")
	f.dima.call(t, "PUT", path, strings.Replace(body, `"favorite":true`, `"favorite":null`, 1), 422, "VALIDATION_ERROR")
	f.dima.call(t, "PUT", bridges+"templates/classic", body, 403, "ROLE_REQUIRED")
	first := f.dima.call(t, "PUT", path, body, 200, "")
	f.admin.call(t, "PUT", path, body, 409, "VERSION_CONFLICT")
	if got := f.admin.call(t, "GET", north+"templates", "", 200, ""); strings.TrimSpace(got) != `{"items":[`+strings.TrimSpace(first)+`]}` {
		t.Fatal(got)
	}
	templated := create(draft, true)
	if templated.Game.Captain == nil || templated.Game.Captain.MemberID != captain || templated.Game.MinToBook != 5 ||
		templated.Game.Roster.Capacity != 9 || !templated.Game.WaitlistEnabled || templated.Management.BookingDeadlineAt != nil ||
		*templated.Management.Reminders.LocalTime != "09:20" || *templated.Game.Conditions.Organizer != "Команда" {
		t.Fatal("draft did not inherit template")
	}
	t.Run("source overrides template and explicit manual fields win", func(t *testing.T) {
		data, err := os.ReadFile("../../../contracts/examples/catalog.json")
		if err != nil {
			t.Fatal(err)
		}
		var catalog struct {
			Items []struct{ Conditions json.RawMessage }
		}
		if err := json.Unmarshal(data, &catalog); err != nil {
			t.Fatal(err)
		}
		facts := catalog.Items[0].Conditions
		merged, err := teams.EventFields(facts, json.RawMessage(`{"series":"Вручную","league":null,"waitlistEnabled":false}`))
		if err != nil {
			t.Fatal(err)
		}
		got := create(string(merged), true).Game
		if *got.Conditions.Organizer != "Клуб" || *got.Conditions.Series != "Вручную" || got.Conditions.League != nil ||
			got.WaitlistEnabled || got.MinToBook != 5 || got.Roster.Capacity != 8 || got.Captain.MemberID != captain {
			t.Fatalf("incorrect precedence: %+v", got)
		}
		if _, err := teams.EventFields(facts, json.RawMessage(`{"organizerLimit":20}`)); err != teams.ErrInvalid {
			t.Fatal("missing limit correction reason")
		}
		if _, err := teams.EventFields(json.RawMessage(`{"capacity":2}`), json.RawMessage(`{}`)); err != teams.ErrInvalid {
			t.Fatal("source set a team preference")
		}
	})

	// The publication service is independent. Put one game in each protected
	// state and compare the complete rows, including snapshots and versions.
	f.exec(t, `UPDATE game SET status='PUBLISHED' WHERE id=$1`, templated.Game.ID)
	f.exec(t, `UPDATE game SET starts_at='2025-01-01',status='FINISHED',roster_frozen_at=now(),
  roster_snapshot='{"names":["До правки"]}',archived_at=now() WHERE id=$1`, global.Game.ID)
	const snapshot = `SELECT jsonb_agg(g ORDER BY id)::text FROM game g WHERE team_id=$1`
	before := f.scalar(t, snapshot, testutil.North)
	update := strings.NewReplacer(`"expectedVersion":0`, `"expectedVersion":1`, `"series":"Серия"`, `"series":"Новая"`,
		`"captainId":"`+captain+`"`, `"captainId":null`, seriesDefaults, customDefaults).Replace(body)
	key := uuid.NewString()
	result := f.admin.request("PUT", path, key, update)
	checkResponse(t, result, 200, "")
	if replay := f.admin.request("PUT", path, key, update); replay.Body.String() != result.Body.String() {
		t.Fatal("template replay changed")
	}
	f.dima.call(t, "PUT", path, update, 409, "VERSION_CONFLICT")
	if f.scalar(t, `SELECT snapshot->>'series' FROM quiz_template_history
  WHERE team_id=$1 AND key='classic' AND version=1 AND snapshot->'defaults'->>'capacity'='9'`, testutil.North) != "Серия" {
		t.Fatal("lost template history")
	}
	f.dima.call(t, "PATCH", north+"settings", `{"expectedVersion":2,"timeZone":"UTC"}`, 200, "")
	f.dima.call(t, "PATCH", north+"settings", `{"expectedVersion":3,"timeZone":"Europe/Moscow","applyToPublished":true}`, 422, "VALIDATION_ERROR")
	f.dima.call(t, "PUT", path, strings.Replace(update, `"expectedVersion":1`, `"expectedVersion":2,"dates":["2026-12-25"]`, 1), 422, "VALIDATION_ERROR")
	if after := f.scalar(t, snapshot, testutil.North); before != after {
		t.Fatal("changed published, historical or already drafted game")
	}
	next := create(draft, true)
	if next.Game.TimeZone != "UTC" || next.Game.Captain.MemberID != northDima || *next.Game.Conditions.Series != "Новая" ||
		next.Game.Roster.Capacity != 7 || f.scalar(t, "SELECT show_price::text||':'||show_address::text FROM game WHERE id=$1", next.Game.ID) != "false:true" {
		t.Fatal("replacement did not reach new drafts")
	}
	if got := f.eva.call(t, "GET", bridges+"templates", "", 200, ""); strings.TrimSpace(got) != `{"items":[]}` {
		t.Fatal("template crossed team boundary")
	}
}

func TestTeamSettingsPublished(t *testing.T) {
	f := setup(t)
	c := f.dima
	create := func(start string) string {
		t.Helper()
		body := fmt.Sprintf(`{"joinCreator":false,"fields":{"title":"Игра","format":"ONLINE",
			"instructions":"В чате","startsAt":%q}}`, start)
		return decode[games.Detail](t, c.call(t, "POST", north+"games", body, 201, "")).Game.ID
	}
	const first = "2026-12-24T18:00:00Z"
	const second = "2026-12-25T18:00:00Z"
	a, b, untouched := create(first), create(second), create(second)
	drafts := fmt.Sprintf(`"drafts":[{"gameId":%q,"expectedVersion":1},{"gameId":%q,"expectedVersion":1},{"gameId":%q,"expectedVersion":1}]`, a, b, untouched)
	preview := decode[games.Preview](t, c.call(t, "POST", north+"schedule/preview", "{"+drafts+"}", 200, ""))
	c.call(t, "POST", north+"schedule/publish", "{"+drafts+`,"expectedPreviewVersion":"`+preview.PreviewVersion+`"}`, 200, "")
	const snapshot = `SELECT jsonb_agg(g ORDER BY id)::text FROM game g WHERE team_id=$1`
	before := f.scalar(t, snapshot, testutil.North)
	c.call(t, "PATCH", north+"settings", `{"expectedVersion":1,"defaults":`+customDefaults+`}`, 200, "")
	if before != f.scalar(t, snapshot, testutil.North) {
		t.Fatal("saving defaults changed published dates")
	}

	// The confirmation screen gets dates and versions from the management list.
	list := decode[struct{ Items []games.Game }](t, c.call(t, "GET", north+"manage/games", "", 200, ""))
	if len(list.Items) != 3 || list.Items[0].ID != a || list.Items[0].Version != 2 || list.Items[0].Conditions.StartsAt.Format(time.RFC3339) != first {
		t.Fatalf("expected the three published dates: %+v", list.Items)
	}
	const fields = `"fields":{"capacity":7,"minToBook":3,"waitlistEnabled":false,"bookingDeadlineAt":"2026-12-24T16:00:00Z",
		"reminders":{"localTime":null,"dayBefore":true,"twoHoursBefore":true}}`
	confirmed := func(start string) string {
		return `{"expectedVersion":2,"confirmedStartsAt":"` + start + `",` + fields + "}"
	}
	path := north + "games/" + a
	c.call(t, "PATCH", path, `{"expectedVersion":2,`+fields+"}", 422, "VALIDATION_ERROR")
	c.call(t, "PATCH", path, confirmed(second), 409, "VERSION_CONFLICT")
	c.call(t, "PATCH", bridges+"games/"+a, confirmed(first), 404, "NOT_FOUND")
	if before != f.scalar(t, snapshot, testutil.North) {
		t.Fatal("invalid confirmation changed data")
	}
	key := uuid.NewString()
	applied := c.request("PATCH", path, key, confirmed(first))
	checkResponse(t, applied, 200, "")
	replay := c.request("PATCH", path, key, confirmed(first))
	checkResponse(t, replay, 200, "")
	if replay.Body.String() != applied.Body.String() {
		t.Fatal("retry changed response")
	}
	detail := decode[games.Detail](t, c.call(t, "GET", path, "", 200, ""))
	if detail.Game.Version != 3 || detail.Game.MinToBook != 3 || detail.Game.WaitlistEnabled ||
		detail.Management.Capacity != 7 || !detail.Management.Reminders.DayBefore || detail.Management.BookingDeadlineAt == nil {
		t.Fatalf("confirmed changes missing: %+v", detail)
	}
	c.call(t, "PATCH", path, confirmed(first), 409, "VERSION_CONFLICT")
	c.call(t, "PATCH", north+"games/"+b, confirmed(second), 200, "")
	if f.scalar(t, "SELECT count(*)::text FROM game WHERE id IN ($1,$2) AND capacity=7 AND version=3", a, b) != "2" {
		t.Fatal("each confirmed game must be updated once")
	}
	if got := f.scalar(t, "SELECT version::text||':'||capacity::text FROM game WHERE id=$1", untouched); got != "2:8" {
		t.Fatal("changed another game on the same day", got)
	}
	if f.scalar(t, "SELECT count(*)::text FROM audit_log WHERE action='GAME_EDITED'") != "2" ||
		f.scalar(t, "SELECT count(*)::text FROM delivery_job WHERE kind='REFRESH_PIN'") != "3" ||
		f.scalar(t, "SELECT timing_version::text FROM game WHERE id=$1", a) != "2" {
		t.Fatal("expected one audit and pin refresh per confirmed date and a new timing version")
	}
	f.exec(t, "UPDATE game SET starts_at='2026-12-19',roster_frozen_at=now(),roster_snapshot='{}' WHERE id=$1", untouched)
	c.call(t, "PATCH", north+"games/"+untouched, confirmed("2026-12-19T00:00:00Z"), 409, "INVALID_STATE")
}

func TestTeamSettingsPublishedRoster(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	f := setupAt(t, now)
	start := now.Add(48 * time.Hour).Format(time.RFC3339)
	// A game-only captain must be able to confirm an edit without team settings access.
	id := f.scalar(t, `INSERT INTO game(team_id, captain_id, title, starts_at, time_zone, details,
		min_to_book, capacity, waitlist_enabled, reminders, status, next_seq)
		VALUES($1,$2,'Вечер',$3,'Europe/Moscow',
			'{"format":"ONLINE","instructions":"В чате","price":{"unit":"UNKNOWN"}}',
			2,2,true,'{}','PUBLISHED',5) RETURNING id`, testutil.Bridges, bridgesDima, start)
	f.exec(t, `INSERT INTO registration(team_id, game_id, guest_name, added_by, status, queue_seq)
		SELECT $1,$2,'Гость '||n,$3,CASE WHEN n<=2 THEN 'MAIN' ELSE 'WAITLIST' END,n
		FROM generate_series(1,4) n`, testutil.Bridges, id, bridgesDima)
	c := f.dima
	path := bridges + "games/" + id
	c.call(t, "GET", bridges+"settings", "", 403, "ROLE_REQUIRED")
	current := decode[games.Detail](t, c.call(t, "GET", path, "", 200, ""))
	if string(current.Game.MyRegistration) != "null" || !current.Game.Actions.CanManage || len(current.Lineup.Waitlist) != 2 {
		t.Fatal(current)
	}
	confirm := fmt.Sprintf(`{"expectedVersion":1,"confirmedStartsAt":%q,"fields":`, start)
	c.call(t, "PATCH", path, confirm+`{"minToBook":1,"capacity":1}}`, 409, "CAPACITY_BELOW_ROSTER")
	c.call(t, "PATCH", path, confirm+`{"waitlistEnabled":false}}`, 409, "WAITLIST_NOT_EMPTY")
	increase := confirm + `{"capacity":3,"showPrice":false}}`
	f.exec(t, "ALTER TABLE delivery_job ADD CONSTRAINT stop_pin CHECK (kind <> 'REFRESH_PIN')")
	c.call(t, "PATCH", path, increase, 500, "INTERNAL_ERROR")
	f.exec(t, "ALTER TABLE delivery_job DROP CONSTRAINT stop_pin")
	if f.scalar(t, "SELECT count(*)::text FROM delivery_job") != "0" ||
		f.scalar(t, "SELECT count(*)::text FROM registration WHERE game_id=$1 AND status='WAITLIST'", id) != "2" {
		t.Fatal("failed pin refresh committed a promotion")
	}
	result := decode[games.Detail](t, c.call(t, "PATCH", path, increase, 200, ""))
	if result.Game.Version != 2 || result.Game.RosterVersion != 1 || len(result.Lineup.Main) != 3 ||
		result.Lineup.Main[2].DisplayName != "Гость 3" || len(result.Lineup.Waitlist) != 1 ||
		f.scalar(t, "SELECT show_price::text FROM game WHERE id=$1", id) != "false" ||
		f.scalar(t, "SELECT count(*)::text FROM delivery_job WHERE kind='PROMOTED'") != "1" {
		t.Fatal("expected a single FIFO promotion and updated conditions")
	}
	other := f.scalar(t, "SELECT id FROM team_member WHERE team_id=$1 AND id<>$2 LIMIT 1", testutil.Bridges, bridgesDima)
	transfer := fmt.Sprintf(`{"expectedVersion":2,"confirmedStartsAt":%q,"fields":{"captainId":%q}}`, start, other)
	lost := decode[games.Detail](t, c.call(t, "PATCH", path, transfer, 200, ""))
	if lost.Management != nil || lost.Game.Actions.CanManage || lost.Game.Actions.CanCancel || lost.Game.Actions.CanRemind {
		t.Fatal("returned managerial actions to the previous captain")
	}
	player := decode[games.Detail](t, c.call(t, "GET", path, "", 200, ""))
	if player.Management != nil || player.Game.Actions.CanManage || player.Game.Actions.CanCancel ||
		player.Game.Actions.CanRemind || player.Game.Captain == nil || player.Game.Captain.MemberID != other {
		t.Fatal("former captain should only see the player card after transfer")
	}
	c.call(t, "PATCH", path, increase, 404, "NOT_FOUND")
}

func TestTeamSettingsTransactions(t *testing.T) {
	f := setup(t)
	const path = north + "settings"
	const update = `{"expectedVersion":1,"city":"Москва"}`
	key := uuid.NewString()
	// An audit failure must also roll back changes to team and the first
	// team_settings insert. The same key remains available for a retry.
	f.exec(t, "ALTER TABLE audit_log ADD CONSTRAINT fail_settings CHECK (action <> 'TEAM_SETTINGS_CHANGED')")
	checkResponse(t, f.dima.request("PATCH", path, key, update), 500, "INTERNAL_ERROR")
	if s := decode[teams.Settings](t, f.admin.call(t, "GET", path, "", 200, "")); s.City != "Санкт-Петербург" || s.Version != 1 {
		t.Fatal("partially committed without audit")
	}
	f.exec(t, "ALTER TABLE audit_log DROP CONSTRAINT fail_settings")
	results := make(chan *httptest.ResponseRecorder, 2)
	start := make(chan struct{})
	for range 2 {
		go func() { <-start; results <- f.dima.request("PATCH", path, key, update) }()
	}
	close(start)
	a, b := <-results, <-results
	checkResponse(t, a, 200, "")
	checkResponse(t, b, 200, "")
	if a.Body.String() != b.Body.String() || f.scalar(t, "SELECT count(*)::text FROM audit_log WHERE action='TEAM_SETTINGS_CHANGED'") != "1" {
		t.Fatal("concurrent retry changed settings twice")
	}

	f.admin.call(t, "PATCH", north+"members/"+northDima, `{"expectedVersion":1,"role":"PLAYER"}`, 200, "")
	checkResponse(t, f.dima.request("PATCH", path, key, update), 403, "ROLE_REQUIRED")

	// Existing templates written before this API can override only a subset
	// of defaults. Pointer-valued fields must not leak between templates.
	f.exec(t, `
  UPDATE team_settings SET deadline_minutes_before_start = 30 WHERE team_id = $1`, testutil.North)
	f.exec(t, `
  INSERT INTO quiz_template(team_id, key, organizer, series, defaults)
  VALUES ($1, 'a', 'Club', 'A', '{"deadlineMinutesBeforeStart":45,"reminders":{"localTime":"09:00"}}'),
         ($1, 'b', 'Club', 'B', '{"capacity":6}')`, testutil.North)
	list := decode[struct{ Items []teams.Template }](t, f.admin.call(t, "GET", north+"templates", "", 200, ""))
	if len(list.Items) != 2 {
		t.Fatal(list)
	}
	x, y := list.Items[0].Defaults, list.Items[1].Defaults
	if *x.DeadlineMinutesBeforeStart != 45 || *y.DeadlineMinutesBeforeStart != 30 || *x.Reminders.LocalTime != "09:00" ||
		*y.Reminders.LocalTime != "12:00" || y.Capacity != 6 || y.MinToBook != 4 || !y.ShowPrice {
		t.Fatal(list)
	}
}
