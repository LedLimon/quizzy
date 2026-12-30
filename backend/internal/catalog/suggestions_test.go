package catalog_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/LedLimon/quizzy/backend/internal/api"
	"github.com/LedLimon/quizzy/backend/internal/booking"
	"github.com/LedLimon/quizzy/backend/internal/catalog"
	"github.com/LedLimon/quizzy/backend/internal/games"
	"github.com/LedLimon/quizzy/backend/internal/identity"
	"github.com/LedLimon/quizzy/backend/internal/storage"
	"github.com/LedLimon/quizzy/backend/internal/teams"
	"github.com/LedLimon/quizzy/backend/internal/testutil"
)

type members struct{}

func (members) IsMember(context.Context, int64, int64) (bool, error) { return true, nil }

type schedule struct {
	code   string
	now    time.Time
	events []catalog.ExternalQuizEvent
}

func (s *schedule) Code() string { return s.code }
func (s *schedule) Fetch(_ context.Context, city catalog.City, from, to time.Time) (catalog.ImportBatch, error) {
	b, err := catalog.NewBatch(s.code, city, from, to)
	if err != nil {
		return b, err
	}
	src := catalog.Source{URL: "https://example.org/list", ReadAt: s.now}
	b.RecordSource(src)
	for _, event := range s.events {
		b.AddEvent(event, src)
	}
	return b, nil
}

func TestTeamSuggestions(t *testing.T) {
	ctx := t.Context()
	db, err := storage.Open(ctx, testutil.Postgres(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	if err := storage.Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	testutil.TwoTeams(t, db)
	if _, err := db.Exec(ctx, `INSERT INTO team_settings(team_id,favorite_leagues,providers,deadline_minutes_before_start)
 VALUES($1,'{Кино}','{club60}',180)`, testutil.North); err != nil {
		t.Fatal(err)
	}
	check := func(sql string, args ...any) {
		t.Helper()
		var ok bool
		if err := db.QueryRow(ctx, sql, args...).Scan(&ok); err != nil || !ok {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	feed := &schedule{code: "club60", now: time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)}
	now := func() time.Time { return feed.now }
	start := now().Add(4 * 24 * time.Hour)
	event := catalog.ExternalQuizEvent{ExternalKey: "7", EventURL: "https://example.org/game/7",
		Organizer: "Клуб", League: "Кино", Number: "7", Title: "Квиз", StartsAt: start, Format: "OFFLINE",
		Venue: "Кафе", Address: "Улица, 1", MaxPlayers: new(6),
		Price: catalog.Price{Unit: "PER_TEAM", AmountKopecks: new(int64(90000))}}
	other := catalog.ExternalQuizEvent{ExternalKey: "8", Title: "Игра", League: "Другая", StartsAt: start.Add(-time.Hour), Format: "ONLINE"}
	syncer := catalog.Syncer{Pool: db, Now: now, Interval: time.Minute, HorizonDays: 14}
	run := func(events ...catalog.ExternalQuizEvent) {
		t.Helper()
		feed.now = feed.now.Add(syncer.Interval)
		feed.events = events
		if err := syncer.RunDue(ctx, catalog.Feed{Provider: feed, City: catalog.City{Name: "Санкт-Петербург", TimeZone: "Europe/Moscow"}, Direct: feed.code == "club60"}); err != nil {
			t.Fatal(err)
		}
	}
	run(event, other)
	access := teams.Access{Pool: db, Now: now, Members: members{}}
	sessions := identity.Sessions{Pool: db, Teams: access, Now: now, BotToken: testutil.BotToken}
	mux := http.NewServeMux()
	api.RegisterManagement(mux, sessions)
	api.RegisterGames(mux, sessions, games.Service{Pool: db, Access: access})
	login := func(id int64) identity.Session {
		t.Helper()
		raw := testutil.SignedLaunch(fmt.Sprintf(`{"id":%d,"first_name":"Игрок"}`, id), "", now())
		s, err := sessions.Login(ctx, raw, uuid.NewString(), "/api/v1/auth/telegram")
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	dima, eva := login(testutil.DimaTelegram), login(5000000004)
	const north = "/api/v1/teams/" + testutil.North
	const bridges = "/api/v1/teams/" + testutil.Bridges
	request := func(session identity.Session, method, path, body, key string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Idempotency-Key", key)
		r.Header.Set("X-CSRF-Token", session.CSRF)
		r.AddCookie(&http.Cookie{Name: "quizzy_session", Value: session.Token})
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}
	call := func(session identity.Session, method, path, body string, status int, result any) {
		t.Helper()
		w := request(session, method, path, body, uuid.NewString())
		if w.Code != status || result != nil && json.Unmarshal(w.Body.Bytes(), result) != nil {
			t.Fatalf("%s %s: want %d, got %d %s", method, path, status, w.Code, w.Body)
		}
	}
	var list catalog.Suggestions
	call(dima, "GET", north+"/catalog", "", 200, &list)
	if len(list.Items) != 2 || !list.Items[0].Favorite || list.Items[0].SelectedGameID != nil || len(list.Items[0].SourceURLs) != 2 ||
		len(list.Sources) != 1 || list.Sources[0].LastSuccessAt == nil || !list.Sources[0].LastSuccessAt.Equal(now()) || list.Sources[0].Warnings == nil {
		t.Fatalf("catalog: %+v", list)
	}
	id := list.Items[0].ID
	call(dima, "GET", bridges+"/catalog", "", 403, nil)
	call(dima, "GET", north+"/catalog?format=ANY", "", 422, nil)
	call(dima, "GET", north+"/catalog?from=2027-01-01T10:00:00Z&to=2027-01-01T10:00:00Z", "", 422, nil)
	for _, q := range []string{"provider=other", "league=Север", "city=Москва", "to=" + start.Format(time.RFC3339)} {
		call(dima, "GET", north+"/catalog?"+q, "", 200, &list)
		for _, item := range list.Items {
			if item.ID == id {
				t.Fatal(q)
			}
		}
	}
	call(dima, "GET", north+"/catalog?league=кино&provider=club60&format=OFFLINE&from="+start.Format(time.RFC3339), "", 200, &list)
	if len(list.Items) != 1 || list.Items[0].ID != id {
		t.Fatal(list)
	}
	// A broken second row must not invalidate a captain's earlier selection.
	broken := other
	broken.StartsAt = time.Time{}
	run(event, broken)
	check(`SELECT status='PARTIAL' AND found=1 AND changed=0 AND problems=1
		AND warnings='["missing start time"]' FROM import_run ORDER BY started_at DESC LIMIT 1`)
	check(`SELECT count(*)=2 AND bool_and(NOT missing AND status<>'CANCELLED') FROM catalog_event`)
	call(dima, "GET", north+"/catalog", "", 200, &list)
	if len(list.Items) != 2 || list.Items[0].ID != id || list.Items[0].Status != "ACTIVE" ||
		list.Items[0].Version != 1 || len(list.Items[0].Warnings) != 0 || list.Sources[0].Status != "PARTIAL" {
		t.Fatalf("valid game in partial schedule: %+v", list)
	}
	checkBlocked := func(item catalog.Suggestion, warning string) {
		t.Helper()
		if item.Status != "CHECK_REQUIRED" || !slices.Equal(item.Warnings, []string{warning}) {
			t.Fatalf("review: %+v", item)
		}
		var problem struct{ Code, Message string }
		body := fmt.Sprintf(`{"catalogEventId":%q,"catalogVersion":%d,"fields":{},"joinCreator":false}`, item.ID, item.Version)
		call(dima, "POST", north+"/games", body, 409, &problem)
		if problem.Code != "INVALID_STATE" || problem.Message != warning {
			t.Fatalf("selection: %+v", problem)
		}
	}
	checkBlocked(list.Items[1], "Не удалось подтвердить условия этой игры в афише.")
	body := fmt.Sprintf(`{"catalogEventId":%q,"catalogVersion":1,"fields":{},"joinCreator":true}`, id)
	call(dima, "POST", north+"/games", strings.Replace(body, "Version\":1", "Version\":2", 1), 409, nil)
	call(dima, "POST", north+"/games", strings.Replace(body, "{}", `{"organizerLimit":8}`, 1), 422, nil)
	var d games.Detail
	key := uuid.NewString()
	first := request(dima, "POST", north+"/games", body, key)
	if first.Code != 201 || json.Unmarshal(first.Body.Bytes(), &d) != nil || d.Management == nil || d.Management.CatalogEventID == nil ||
		*d.Management.CatalogEventID != id || d.Management.Capacity != 6 || d.Game.Conditions.Title != event.Title {
		t.Fatal(first.Code, first.Body)
	}
	if again := request(dima, "POST", north+"/games", body, key); again.Body.String() != first.Body.String() {
		t.Fatal(again.Body)
	}
	call(dima, "POST", north+"/games", body, 409, nil)
	run(event, other)
	check(`SELECT status='OK' AND found=2 AND changed=0 AND problems=0 FROM import_run ORDER BY started_at DESC LIMIT 1`)
	check(`SELECT count(*)=2 AND bool_and(status='ACTIVE') FROM catalog_event`)
	check(`SELECT count(*)=2 FROM source_event_version`)
	call(dima, "GET", north+"/catalog", "", 200, &list)
	if len(list.Items) != 2 || len(list.Items[1].Warnings) != 0 || list.Items[0].Version != 1 {
		t.Fatalf("recovered schedule: %+v", list)
	}
	broken = other
	broken.Price = catalog.Price{Unit: "PER_PERSON", AmountKopecks: new(int64(-1))}
	run(event, broken)
	call(dima, "GET", north+"/catalog", "", 200, &list)
	checkBlocked(list.Items[1], "Не удалось подтвердить цену игры.")
	run(event, other)
	game := north + "/games/" + d.Game.ID
	call(dima, "GET", north+"/catalog", "", 200, &list)
	if list.Items[0].SelectedGameID == nil || *list.Items[0].SelectedGameID != d.Game.ID {
		t.Fatal(list)
	}
	call(eva, "GET", bridges+"/catalog?league=Кино", "", 200, &list)
	if len(list.Items) != 1 || list.Items[0].SelectedGameID != nil || list.Items[0].Favorite {
		t.Fatal(list)
	}
	var foreign games.Detail
	call(eva, "POST", bridges+"/games", strings.Replace(body, "{}", `{"capacity":4,"title":"Своя игра"}`, 1), 201, &foreign)
	foreignBatch := fmt.Sprintf(`"drafts":[{"gameId":%q,"expectedVersion":1}]`, foreign.Game.ID)
	var foreignPreview games.Preview
	call(eva, "POST", bridges+"/schedule/preview", "{"+foreignBatch+"}", 200, &foreignPreview)
	call(dima, "PATCH", game, `{"expectedVersion":1,"fields":{"capacity":5,"price":{"unit":"PER_TEAM","amountKopecks":71000,"extra":null,"sourceText":null}}}`, 200, &d)
	batch := fmt.Sprintf(`"drafts":[{"gameId":%q,"expectedVersion":2}]`, d.Game.ID)
	var preview games.Preview
	call(dima, "POST", north+"/schedule/preview", "{"+batch+"}", 200, &preview)
	// Remove the manual preference so only a publication can mark this league.
	if _, err := db.Exec(ctx, `UPDATE team_settings SET favorite_leagues='{}' WHERE team_id=$1`, testutil.North); err != nil {
		t.Fatal(err)
	}
	call(dima, "GET", north+"/catalog?league=Кино", "", 200, &list)
	if len(list.Items) != 1 || list.Items[0].Favorite {
		t.Fatalf("preview counted as publication: %+v", list.Items)
	}
	call(dima, "POST", north+"/schedule/publish", "{"+batch+`,"expectedPreviewVersion":"`+preview.PreviewVersion+`"}`, 200, nil)
	call(dima, "GET", north+"/catalog", "", 200, &list)
	if len(list.Items) != 2 || list.Items[0].ID != id || !list.Items[0].Favorite || list.Items[1].Favorite {
		t.Fatalf("published without booking: %+v", list.Items)
	}
	call(eva, "GET", bridges+"/catalog?league=Кино", "", 200, &list)
	if len(list.Items) != 1 || list.Items[0].Favorite {
		t.Fatalf("another team's publication: %+v", list.Items)
	}
	sourceTasks := func(session identity.Session, team string) []booking.Task {
		t.Helper()
		var response struct{ Items []booking.Task }
		call(session, "GET", team+"/tasks", "", 200, &response)
		return slices.DeleteFunc(response.Items, func(t booking.Task) bool { return t.SourceChange == nil })
	}
	tasks := func() []booking.Task { return sourceTasks(dima, north) }
	task := func(kind string) booking.Task {
		t.Helper()
		items := tasks()
		if len(items) != 1 || items[0].Kind != kind {
			t.Fatalf("want %s, got %+v", kind, items)
		}
		return items[0]
	}
	event.Venue = "Зал"
	event.Price.AmountKopecks = new(int64(120000))
	event.StartsAt = start.Add(time.Hour)
	run(event, other)
	// A source revision invalidates the other team's old preview, without
	// changing their draft or opening a task for an unpublished game.
	call(eva, "POST", bridges+"/schedule/publish", "{"+foreignBatch+`,"expectedPreviewVersion":"`+foreignPreview.PreviewVersion+`"}`, 409, nil)
	change := task("SOURCE_CHANGED")
	run(event, other)
	if again := task("SOURCE_CHANGED"); again.ID != change.ID || again.Version != change.Version {
		t.Fatal(again)
	}
	check(`SELECT count(*)=1 FROM captain_task WHERE kind='SOURCE_CHANGED'`)
	var diff catalog.SourceChange
	if json.Unmarshal(change.SourceChange, &diff) != nil || len(diff.Changes) != 3 || diff.Changes[0].Field != "price" || !diff.Changes[0].Overridden || diff.Version != 2 {
		t.Fatal(string(change.SourceChange))
	}
	path := "/tasks/" + change.ID + "/resolve"
	decision := func(task booking.Task, choice string) string {
		return fmt.Sprintf(`{"expectedVersion":%d,"decision":"%s_SOURCE"}`, task.Version, choice)
	}
	call(eva, "POST", bridges+path, decision(change, "ACCEPT"), 404, nil)
	call(login(5000000007), "POST", north+path, decision(change, "ACCEPT"), 403, nil)
	call(dima, "POST", north+path, decision(change, "REJECT"), 200, nil)
	run(event, other)
	if len(tasks()) != 0 {
		t.Fatal("reopened rejection")
	}
	check(`SELECT accepted_version=1 AND rejected_version=2 FROM game_source_snapshot WHERE game_id=$1`, d.Game.ID)
	event.Venue = "Новый зал"
	run(event, other)
	latest := task("SOURCE_CHANGED")
	if latest.ID != change.ID || latest.Version <= change.Version || !strings.Contains(string(latest.SourceChange), "Кафе") {
		t.Fatal(latest)
	}
	call(dima, "POST", north+path, decision(change, "ACCEPT"), 409, nil)
	call(dima, "PATCH", game, `{"expectedVersion":3,"confirmedStartsAt":"`+start.Format(time.RFC3339)+`","fields":{"note":"Важно"}}`, 200, nil)
	call(dima, "POST", north+path, decision(latest, "ACCEPT"), 409, nil)
	latest = task("SOURCE_CHANGED")
	key = uuid.NewString()
	responses := make(chan *httptest.ResponseRecorder, 2)
	for range 2 {
		go func() { responses <- request(dima, "POST", north+path, decision(latest, "ACCEPT"), key) }()
	}
	a, b := <-responses, <-responses
	if a.Code != 200 || a.Body.String() != b.Body.String() {
		t.Fatal(a.Code, a.Body, b.Code, b.Body)
	}
	run(event, other)
	if len(tasks()) != 0 {
		t.Fatal("reopened acceptance")
	}
	check(`SELECT g.details->>'venue'='Новый зал' AND g.capacity=5 AND g.details->'price'->>'amountKopecks'='71000'
 AND g.starts_at=$2 AND booking_deadline_at=starts_at-interval '3 hours' AND g.note='Важно'
 AND original_version=1 AND accepted_version=3 AND rejected_version=2 AND accepted_data->>'Venue'='Новый зал'
 AND (SELECT count(*) FROM registration WHERE game_id=g.id AND status='MAIN')=1
 AND (SELECT count(*) FROM delivery_job WHERE game_id=g.id AND kind='GAME_CHANGED')=1
 AND EXISTS(SELECT FROM delivery_job WHERE game_id=g.id AND kind='REMINDER' AND status='PENDING')
 FROM game g JOIN game_source_snapshot b ON b.game_id=g.id WHERE g.id=$1`, d.Game.ID, event.StartsAt)
	check(`SELECT details->>'venue'='Кафе' AND title='Своя игра' AND capacity=4 AND version=1 AND status='DRAFT' FROM game WHERE team_id=$1`, testutil.Bridges)
	success := now()
	run()
	call(dima, "GET", north+"/catalog", "", 200, &list)
	if list.Sources[0].Status != "PARTIAL" || !list.Sources[0].LastSuccessAt.Equal(success) || len(tasks()) != 0 {
		t.Fatal(list)
	}
	run(other)
	missing := task("SOURCE_MISSING")
	call(dima, "POST", north+path, decision(missing, "ACCEPT"), 422, nil)
	run(event, other)
	if len(tasks()) != 0 {
		t.Fatal("missing after recovery")
	}
	call(eva, "POST", bridges+"/schedule/preview", "{"+foreignBatch+"}", 200, &foreignPreview)
	call(eva, "POST", bridges+"/schedule/publish", "{"+foreignBatch+`,"expectedPreviewVersion":"`+foreignPreview.PreviewVersion+`"}`, 200, nil)
	feed.code = "other"
	similar := event
	similar.StartsAt = similar.StartsAt.Add(time.Hour)
	run(similar)
	task("POSSIBLE_DUPLICATE")
	feed.code = "club60"
	event.Venue = "Третий зал"
	run(event, other)
	duplicate := task("POSSIBLE_DUPLICATE")
	feed.code = "other"
	similar.Organizer, similar.League = "Другой клуб", "Музыка"
	run(similar)
	// Only the other card changed in this run. Both captains must see the
	// pending move against their own baseline, with the old decision expired.
	for _, items := range [][]booking.Task{tasks(), sourceTasks(eva, bridges)} {
		if len(items) != 1 || items[0].Kind != "SOURCE_CHANGED" || !slices.Contains(items[0].Decisions, "ACCEPT_SOURCE") ||
			!strings.Contains(string(items[0].SourceChange), "Третий зал") {
			t.Fatalf("after clarification: %+v", items)
		}
	}
	call(dima, "POST", north+path, decision(duplicate, "REJECT"), 409, nil)
	check(`SELECT count(*)=2 AND bool_and(g.catalog_event_id=$1 AND g.status='PUBLISHED' AND
		(SELECT count(*) FROM registration WHERE game_id=g.id AND status='MAIN')=1 AND
		CASE WHEN g.team_id=$2 THEN g.details->>'venue'='Новый зал' AND g.capacity=5 AND b.overrides ? 'price'
		ELSE g.details->>'venue'='Кафе' AND g.title='Своя игра' AND g.capacity=4 AND b.overrides ? 'title' END)
		FROM game g JOIN game_source_snapshot b ON b.game_id=g.id`, id, testutil.North)
	run(event)
	task("POSSIBLE_DUPLICATE")
	check(`SELECT count(DISTINCT catalog_event_id)=2 FROM source_event WHERE external_key='7'`)
	feed.code = "club60"
	event.Cancelled = true
	run(event, other)
	cancelled := task("SOURCE_CANCELLED")
	if !cancelled.Urgent || slices.Contains(cancelled.Decisions, "ACCEPT_SOURCE") {
		t.Fatal(cancelled)
	}
	check(`SELECT status='PUBLISHED' AND version=5 FROM game WHERE id=$1`, d.Game.ID)
	call(dima, "POST", game+"/cancel", `{"expectedVersion":5,"reason":"Отмена"}`, 200, nil)
	call(dima, "POST", north+path, decision(cancelled, "REJECT"), 409, nil)
	event.Cancelled = false
	event.Venue = "Закрыто"
	run(event, other)
	feed.code = "other"
	run(similar)
	feed.code = "club60"
	if len(tasks()) != 0 {
		t.Fatal("reopened archived game")
	}
	check(`SELECT status='CANCELLED' AND details->>'venue'='Новый зал' AND roster_snapshot IS NOT NULL FROM game WHERE id=$1`, d.Game.ID)

	// The publication remains in the team's history even after cancellation.
	next := event
	next.ExternalKey, next.Number, next.Title = "9", "9", "Следующая игра"
	next.StartsAt, next.EventURL = start.Add(48*time.Hour), "https://example.org/game/9"
	next.Organizer, next.League = " КЛУБ ", "кино"
	other.Organizer, other.StartsAt = event.Organizer, start.Add(24*time.Hour)
	run(next, other)
	call(dima, "GET", north+"/catalog?from="+other.StartsAt.Format(time.RFC3339), "", 200, &list)
	if len(list.Items) != 2 || list.Items[0].Conditions["title"] != next.Title || !list.Items[0].Favorite || list.Items[1].Favorite {
		t.Fatalf("next edition after cancellation: %+v", list.Items)
	}
}
