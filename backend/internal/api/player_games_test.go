package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/LedLimon/quizzy/backend/internal/api"
	"github.com/LedLimon/quizzy/backend/internal/games"
	"github.com/LedLimon/quizzy/backend/internal/identity"
	"github.com/LedLimon/quizzy/backend/internal/roster"
	"github.com/LedLimon/quizzy/backend/internal/storage"
	"github.com/LedLimon/quizzy/backend/internal/teams"
	"github.com/LedLimon/quizzy/backend/internal/testutil"
)

func TestPlayerGames(t *testing.T) {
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
	// The roster service checks PostgreSQL's clock at mutation time.
	clock := time.Now().UTC().Truncate(24 * time.Hour).Add(36 * time.Hour)
	now := func() time.Time { return clock }
	adapter := &membership{}
	access := teams.Access{Pool: pool, Now: now, Members: adapter}
	sessions := identity.Sessions{Pool: pool, Now: now, Teams: access, BotToken: testToken}
	mux := http.NewServeMux()
	api.RegisterAuth(mux, sessions)
	api.RegisterGames(mux, sessions, games.Service{Pool: pool, Access: access})
	anon := client{Handler: mux}
	c := anon.login(t, uuid.NewString(), signed(dima, "north", clock), clock.Add(time.Hour))
	const all, mine = "/api/v1/games", "/api/v1/me/games"
	const north = "/api/v1/teams/" + testutil.North + "/games/"
	const bridges = "/api/v1/teams/" + testutil.Bridges + "/games/"
	get := func(t *testing.T, path string, out any) string {
		t.Helper()
		rec := gameCall(c, "GET", path, "", "")
		if rec.Code != 200 || rec.Header().Get("Cache-Control") != "no-store" || json.Unmarshal(rec.Body.Bytes(), out) != nil {
			t.Fatalf("GET %s: %d %s", path, rec.Code, rec.Body)
		}
		return strings.TrimSpace(rec.Body.String())
	}
	t.Run("empty schedule", func(t *testing.T) {
		for _, path := range []string{all, mine} {
			checkError(t, gameCall(anon, "GET", path, "", ""), 401, "SESSION_EXPIRED")
			if body := get(t, path, new(any)); body != `{"items":[],"nextCursor":null}` {
				t.Fatal(body)
			}
		}
	})
	t.Run("invalid filters", func(t *testing.T) {
		for _, query := range []string{"teamId=no", "limit=0", "limit=101", "cursor=bad", "available=1",
			"notJoined=true&notJoined=false", "from=yesterday", "from=2026-12-20T12:00:00Z&to=2026-12-20T12:00:00Z"} {
			rec := gameCall(c, "GET", all+"?"+query, "", "")
			var data struct{ Code string }
			if rec.Code != 422 || json.Unmarshal(rec.Body.Bytes(), &data) != nil || data.Code != "VALIDATION_ERROR" {
				t.Fatalf("%s: %d %s", query, rec.Code, rec.Body)
			}
		}
	})
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	const a = "00000000-0000-4000-8000-000000000011"
	const b = "00000000-0000-4000-8000-000000000012"
	event := uuid.NewString()
	add := func(id, team, status string, start time.Duration) {
		exec(`INSERT INTO game(id,team_id,status,title,starts_at,time_zone,details,min_to_book,capacity,waitlist_enabled,reminders)
			VALUES ($1,$2,$3,'Квиз',$4,'Europe/Moscow',
			'{"format":"ONLINE","instructions":"В чате","price":{"unit":"PER_TEAM","amountKopecks":210000}}',1,4,true,'{}')`,
			id, team, status, clock.Add(start))
	}
	const untilEvent = 61 * time.Minute
	add(a, testutil.North, "PUBLISHED", untilEvent)
	add(b, testutil.Bridges, "PUBLISHED", untilEvent)
	exec(`INSERT INTO catalog_event(id,city,time_zone,starts_at,data)
		VALUES ($1,'Санкт-Петербург','Europe/Moscow',$2,'{"Title":"Квиз"}')`, event, clock.Add(untilEvent))
	exec(`UPDATE game SET catalog_event_id=$1`, event)
	t.Run("player card", func(t *testing.T) {
		var detail games.Detail
		body := get(t, bridges+b, &detail)
		if detail.Game.ID != b || !detail.Game.Actions.CanJoin || detail.Management != nil ||
			detail.Game.Actions.CanManage || strings.Contains(body, testutil.North) {
			t.Fatal(body)
		}
		checkError(t, gameCall(c, "GET", north+b, "", ""), 404, "NOT_FOUND")
	})

	actor, err := sessions.Authenticate(ctx, c.cookie.Value)
	if err != nil {
		t.Fatal(err)
	}
	registrations := roster.Service{DB: pool, Access: access}
	command := func(team, id string) roster.Command {
		return roster.Command{Caller: roster.Session(actor), TeamID: team, GameID: id, Key: uuid.NewString()}
	}
	join := func(team, id string) string {
		t.Helper()
		result, err := registrations.Join(ctx, roster.JoinCommand{Command: command(team, id)})
		if err != nil {
			t.Fatal(err)
		}
		return result.Registration.ID
	}
	exec(`UPDATE game SET booking_status='CONFIRMED', confirmed_seats=2, next_seq=5`)
	exec(`INSERT INTO registration(team_id, game_id, guest_name, added_by, status, queue_seq)
		SELECT g.team_id, g.id, 'Гость ' || n, m.id, CASE WHEN n<=2 THEN 'MAIN' ELSE 'WAITLIST' END, n
		FROM game g JOIN team_member m ON m.team_id=g.team_id CROSS JOIN generate_series(1,3) n
		WHERE m.user_id=$1 AND (g.id=$2 OR n=1)`, testutil.Dima, b)
	mainID := join(testutil.North, a)
	reserveID := join(testutil.Bridges, b)
	type personalPage struct {
		Items      []games.PersonalGame
		NextCursor *string
	}
	type gamesPage struct {
		Items      []games.Game
		NextCursor *string
	}
	t.Run("one event, separate teams and private conflicts across pages", func(t *testing.T) {
		var page personalPage
		get(t, mine+"?limit=1", &page)
		if len(page.Items) != 1 || page.NextCursor == nil || page.Items[0].Game.ID != a ||
			!slices.Equal(page.Items[0].Overlaps, []games.Overlap{{TeamID: testutil.Bridges, GameID: b, Status: "WAITLIST"}}) {
			t.Fatalf("first page: %+v", page)
		}
		g := page.Items[0].Game
		if !g.Actions.WarnBeforeLeave || !g.Actions.CanManage || !g.Actions.CanLeave || g.Actions.CanJoin ||
			g.Estimate == nil || g.Estimate.GamePerPersonKopecks == nil || *g.Estimate.GamePerPersonKopecks != 105000 {
			t.Fatalf("confirmed booking: %+v", g)
		}
		get(t, mine+"?limit=1&cursor="+*page.NextCursor, &page)
		if len(page.Items) != 1 || page.NextCursor != nil || page.Items[0].Game.ID != b ||
			!slices.Equal(page.Items[0].Overlaps, []games.Overlap{{TeamID: testutil.North, GameID: a, Status: "MAIN"}}) {
			t.Fatalf("second page: %+v", page)
		}
		get(t, mine+"?teamId="+testutil.Bridges, &page)
		if len(page.Items) != 1 || len(page.Items[0].Overlaps) != 1 {
			t.Fatalf("team filter hid conflict: %+v", page)
		}
		var detail games.Detail
		body := get(t, bridges+b, &detail)
		var reg roster.Registration
		if json.Unmarshal(detail.Game.MyRegistration, &reg) != nil || reg.ID != reserveID || reg.Status != "WAITLIST" ||
			reg.Position == nil || *reg.Position != 2 || detail.Game.Roster.Capacity != 2 || len(detail.Lineup.Waitlist) != 2 ||
			detail.Lineup.Waitlist[1].RegistrationID != reserveID || detail.Game.Actions.WarnBeforeLeave ||
			!detail.Game.Actions.CanLeave || detail.Game.Actions.CanJoin || strings.Contains(body, mainID) {
			t.Fatal(body)
		}
		var list gamesPage
		body = get(t, all+"?teamId="+testutil.Bridges, &list)
		if len(list.Items) != 1 || list.Items[0].ID != b || strings.Contains(body, testutil.North) ||
			strings.Contains(body, "overlaps") || strings.Contains(body, mainID) {
			t.Fatal(body)
		}
	})

	current, second, moved, draft := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	add(current, testutil.Bridges, "PUBLISHED", 0)
	add(second, testutil.North, "PUBLISHED", 4*time.Hour)
	add(moved, testutil.North, "PUBLISHED", 6*time.Hour)
	add(draft, testutil.Bridges, "DRAFT", time.Hour)
	add(uuid.NewString(), testutil.Bridges, "PUBLISHED", -3*time.Hour)
	join(testutil.North, moved)
	exec(`UPDATE game SET starts_at=starts_at+interval '20 days' WHERE id=$1`, moved)
	exec(`UPDATE game SET booking_deadline_at=$2 WHERE id=$1`, second, clock.Add(-time.Hour))
	checkList := func(t *testing.T, path string, ids ...string) []games.Game {
		t.Helper()
		var page gamesPage
		body := get(t, path, &page)
		var got []string
		for _, g := range page.Items {
			got = append(got, g.ID)
		}
		if !slices.Equal(got, ids) || page.NextCursor != nil || strings.Contains(body, "overlaps") {
			t.Fatalf("%s: got %v, want %v", path, got, ids)
		}
		return page.Items
	}
	t.Run("current game, half-open dates, seats and rescheduling", func(t *testing.T) {
		list := checkList(t, all, current, a, b, second, moved)
		if list[0].Actions.CanJoin || list[0].Actions.CanLeave || !list[3].BookingAtRisk || !list[3].Actions.CanJoin {
			t.Fatal("wrong actions at kickoff or after booking deadline")
		}
		checkList(t, all+"?available=true", second, moved)
		checkList(t, all+"?notJoined=true", current, second)
		checkList(t, all+"?available=true&notJoined=true", second)
		checkList(t, all+"?from="+clock.Add(untilEvent).Format(time.RFC3339)+"&to="+clock.Add(4*time.Hour).Format(time.RFC3339), a, b)
		var page personalPage
		get(t, mine, &page)
		if len(page.Items) != 3 || page.Items[2].Game.ID != moved || page.Items[2].Overlaps == nil || len(page.Items[2].Overlaps) != 0 {
			t.Fatalf("personal schedule: %+v", page)
		}
		checkError(t, gameCall(c, "GET", bridges+draft, "", ""), 404, "NOT_FOUND")
		var detail games.Detail
		get(t, north+a, &detail)
		if detail.Management == nil || detail.Management.Capacity != 4 || detail.Game.Roster.Capacity != 2 {
			t.Fatal("lost management or confirmed capacity")
		}
	})
	t.Run("current registration closes at kickoff and disappears at the explicit end", func(t *testing.T) {
		exec(`UPDATE game SET starts_at=$1, ends_at=$2 WHERE id=$3`, clock, clock.Add(untilEvent), moved)
		defer exec(`UPDATE game SET starts_at=$1, ends_at=NULL WHERE id=$2`, clock.Add(20*24*time.Hour+6*time.Hour), moved)
		var page personalPage
		get(t, mine, &page)
		if len(page.Items) != 3 || page.Items[0].Game.ID != moved || len(page.Items[0].Overlaps) != 0 ||
			page.Items[0].Game.Actions.CanLeave || page.Items[0].Game.Actions.CanJoin {
			t.Fatal("an adjacent interval must not conflict or allow registration")
		}
		exec(`UPDATE game SET starts_at=$1, ends_at=$2 WHERE id=$3`, clock.Add(-time.Hour), clock, moved)
		get(t, mine, &page)
		if len(page.Items) != 2 || page.Items[0].Game.ID != a || page.Items[1].Game.ID != b {
			t.Fatal("explicit end ignored")
		}
	})
	before := get(t, bridges+b, new(any))
	_, err = registrations.Leave(ctx, roster.LeaveCommand{Command: command(testutil.North, a),
		RegistrationID: mainID, ExpectedStatus: "MAIN", ExpectedWarnBeforeLeave: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Run("leave updates both views without changing the other team", func(t *testing.T) {
		var page personalPage
		get(t, mine, &page)
		if len(page.Items) != 2 || page.Items[0].Game.ID != b || len(page.Items[0].Overlaps) != 0 ||
			get(t, bridges+b, new(any)) != before {
			t.Fatal("stale conflict or unrelated card changed")
		}
		list := checkList(t, all+"?notJoined=true&available=true", a, second)
		if !list[0].Actions.CanJoin || string(list[0].MyRegistration) != "null" {
			t.Fatal("LEFT still visible")
		}
	})
	t.Run("declined, full and frozen games", func(t *testing.T) {
		exec(`UPDATE game SET booking_status='DECLINED' WHERE id IN ($1,$2)`, moved, second)
		list := checkList(t, all+"?teamId="+testutil.North, a, second, moved)
		if list[1].Actions.CanJoin || !list[2].Actions.CanLeave {
			t.Fatal("decline must only close joining")
		}
		exec(`UPDATE game SET confirmed_seats=1 WHERE id=$1`, a)
		list = checkList(t, all+"?teamId="+testutil.North, a, second, moved)
		if !list[0].Actions.CanJoin {
			t.Fatal("waitlist should be available")
		}
		checkList(t, all+"?available=true")
		exec(`UPDATE game SET waitlist_enabled=false WHERE id=$1`, a)
		exec(`UPDATE game SET roster_frozen_at=now(), roster_snapshot='{}' WHERE id=$1`, moved)
		list = checkList(t, all+"?teamId="+testutil.North, a, second, moved)
		if list[0].Actions.CanJoin || list[2].Actions.CanLeave {
			t.Fatal("closed registrations must have no action")
		}
	})
	t.Run("cancellation and revoked access", func(t *testing.T) {
		exec(`UPDATE game SET status='CANCELLED', archived_at=now(), roster_frozen_at=now(), roster_snapshot='{}' WHERE id=$1`, a)
		checkList(t, all, current, b, second, moved)
		var first gamesPage
		get(t, all+"?limit=1", &first)
		if first.NextCursor == nil || len(first.Items) != 1 || first.Items[0].ID != current {
			t.Fatal("missing cursor before revocation")
		}
		exec(`UPDATE team_member SET active=false WHERE team_id=$1 AND user_id=$2`, testutil.Bridges, testutil.Dima)
		checkList(t, all, second, moved)
		var next gamesPage
		get(t, all+"?limit=1&cursor="+*first.NextCursor, &next)
		if len(next.Items) != 1 || next.Items[0].ID != second {
			t.Fatal("cursor retained revoked team")
		}
		var page personalPage
		if body := get(t, mine, &page); len(page.Items) != 1 || strings.Contains(body, testutil.Bridges) {
			t.Fatal(body)
		}
		for _, path := range []string{bridges + b, all + "?teamId=" + testutil.Bridges, mine + "?teamId=" + testutil.Bridges} {
			checkError(t, gameCall(c, "GET", path, "", ""), 404, "NOT_FOUND")
		}
		adapter.offline = true
		checkError(t, gameCall(c, "GET", mine, "", ""), 503, "MEMBERSHIP_UNAVAILABLE")
		adapter.offline = false
		adapter.onCheck = func(int64) { clock = clock.Add(time.Hour) }
		checkError(t, gameCall(c, "GET", all, "", ""), 401, "SESSION_EXPIRED")
	})
	t.Run("logout commits while the schedule waits for its session", func(t *testing.T) {
		adapter.onCheck = nil
		loginKey := uuid.NewString()
		reader := anon.login(t, loginKey, signed(dima, "north", clock), clock.Add(time.Hour))
		wait, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		logout, err := pool.Begin(wait)
		if err != nil {
			t.Fatal(err)
		}
		defer logout.Rollback(ctx)
		if _, err := logout.Exec(wait, `UPDATE app_session SET logout_key=$1, logout_hash=decode(repeat('00',32),'hex')
			WHERE user_id=$2 AND login_key=$3`, uuid.NewString(), testutil.Dima, loginKey); err != nil {
			t.Fatal(err)
		}
		result := make(chan *httptest.ResponseRecorder, 1)
		go func() { result <- gameCall(reader, "GET", mine, "", "") }()
		for {
			var blocked bool
			if err := pool.QueryRow(wait, `SELECT EXISTS (SELECT FROM pg_stat_activity WHERE $1=ANY(pg_blocking_pids(pid)))`,
				logout.Conn().PgConn().PID()).Scan(&blocked); err != nil {
				t.Fatal(err)
			}
			if blocked {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if err := logout.Commit(wait); err != nil {
			t.Fatal(err)
		}
		checkError(t, <-result, 401, "SESSION_EXPIRED")
	})
}
