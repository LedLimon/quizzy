package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/LedLimon/quizzy/backend/internal/api"
	"github.com/LedLimon/quizzy/backend/internal/games"
	"github.com/LedLimon/quizzy/backend/internal/identity"
	"github.com/LedLimon/quizzy/backend/internal/roster"
	"github.com/LedLimon/quizzy/backend/internal/teams"
	"github.com/LedLimon/quizzy/backend/internal/testutil"
)

type archiveMembers struct{ leftBridges bool }

func (m *archiveMembers) IsMember(_ context.Context, chat, user int64) (bool, error) {
	return !(m.leftBridges && chat == -1000000000002 && user == testutil.DimaTelegram), nil
}

func TestArchive(t *testing.T) {
	ctx := t.Context()
	pool, main := testutil.RegistrationGame(t)
	clock := time.Now().UTC().Truncate(time.Second)
	now := func() time.Time { return clock }
	members := &archiveMembers{}
	access := teams.Access{Pool: pool, Now: now, Members: members}
	sessions := identity.Sessions{Pool: pool, Now: now, Teams: access, BotToken: testToken}
	service := games.Service{Pool: pool, Access: access}
	mux := http.NewServeMux()
	api.RegisterAuth(mux, sessions)
	api.RegisterGames(mux, sessions, service)
	anon := client{Handler: mux}
	login := func(user, team string) client {
		return anon.login(t, uuid.NewString(), signed(user, team, clock), clock.Add(time.Hour))
	}
	c := login(dima, "north")
	const mine = "/api/v1/me/games?view=archive"
	const all = "/api/v1/games?view=archive"
	const north = "/api/v1/teams/" + testutil.North + "/games/"
	const bridges = "/api/v1/teams/" + testutil.Bridges + "/games/"
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	get := func(t *testing.T, path string, out any) string {
		t.Helper()
		rec := gameCall(c, "GET", path, "", "")
		if rec.Code != 200 || rec.Header().Get("Cache-Control") != "no-store" || json.Unmarshal(rec.Body.Bytes(), out) != nil {
			t.Fatalf("GET %s: %d %s", path, rec.Code, rec.Body)
		}
		return strings.TrimSpace(rec.Body.String())
	}
	for _, path := range []string{mine, all} {
		if body := get(t, path, new(any)); body != `{"items":[],"nextCursor":null}` {
			t.Fatal(body)
		}
		checkError(t, gameCall(c, "GET", path+"&cursor=bad", "", ""), 422, "VALIDATION_ERROR")
	}

	start := clock.Add(24*time.Hour + 123456*time.Microsecond)
	const details = `{"format":"ONLINE","instructions":"В чате","price":{"unit":"PER_TEAM","amountKopecks":210000}}`
	exec(`UPDATE game SET starts_at=$1, details=$2, title='Повторная запись'`, start, details)
	reserve, captain, cancelled := uuid.NewString(), uuid.NewString(), uuid.NewString()
	add := func(id, team, title string, at time.Time, assigned bool) {
		exec(`INSERT INTO game(id,team_id,status,title,starts_at,time_zone,details,min_to_book,capacity,waitlist_enabled,reminders,captain_id)
			SELECT $1,team_id,'PUBLISHED',$2,$3,'Europe/Moscow',$4,1,1,true,'{}',CASE WHEN $5 THEN id END
			FROM team_member WHERE team_id=$6 AND user_id=$7`, id, title, at, details, assigned, team, testutil.Dima)
	}
	add(reserve, testutil.Bridges, "Очередь", start, false)
	add(captain, testutil.Bridges, "Только капитан", start.Add(time.Hour), true)
	add(cancelled, testutil.North, "Отмена", start.Add(60*24*time.Hour), true)
	exec(`INSERT INTO registration(team_id,game_id,guest_name,added_by,status,queue_seq)
		SELECT team_id,$1,'Гость '||n,id,CASE WHEN n=1 THEN 'MAIN' ELSE 'WAITLIST' END,n
		FROM team_member CROSS JOIN generate_series(1,2) n WHERE team_id=$2 AND user_id=$3`,
		reserve, testutil.Bridges, testutil.Eva)
	exec(`UPDATE game SET next_seq=3 WHERE id=$1`, reserve)
	register := func(path, leaveID string) string {
		t.Helper()
		method := "PUT"
		path += "/registrations/me"
		if leaveID != "" {
			method = "DELETE"
			path += "?registrationId=" + leaveID + "&expectedStatus=MAIN&expectedWarnBeforeLeave=false"
		}
		rec := gameCall(c, method, path, uuid.NewString(), "")
		var res roster.RosterResult
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &res) != nil || res.Registration == nil {
			t.Fatalf("%s %s: %d %s", method, path, rec.Code, rec.Body)
		}
		return res.Registration.ID
	}
	old := register(north+main, "")
	register(north+main, old)
	rejoined := register(north+main, "")
	waiting := register(bridges+reserve, "")
	var lastLeft string
	for range 2 {
		lastLeft = register(north+cancelled, "")
		register(north+cancelled, lastLeft)
	}
	clock = clock.Add(60 * 24 * time.Hour)
	if err := service.ProcessLifecycle(ctx); err != nil {
		t.Fatal(err)
	}
	c = login(dima, "north")
	rec := gameCall(c, "POST", north+cancelled+"/cancel", uuid.NewString(), `{"expectedVersion":1,"reason":"Площадка закрыта"}`)
	if rec.Code != 200 {
		t.Fatalf("cancel: %d %s", rec.Code, rec.Body)
	}
	exec(`UPDATE team SET name='Новое название' WHERE id=$1`, testutil.Bridges)
	exec(`UPDATE team_member SET display_name='Новое имя' WHERE user_id=$1`, testutil.Dima)

	type personalPage struct {
		Items      []games.PersonalGame
		NextCursor *string
	}
	type gamesPage struct {
		Items      []games.Game
		NextCursor *string
	}
	t.Run("one last registration per game, including LEFT", func(t *testing.T) {
		var p personalPage
		body := get(t, mine, &p)
		if len(p.Items) != 3 || p.NextCursor != nil || p.Items[0].Game.ID != cancelled || strings.Contains(body, old) {
			t.Fatal(body)
		}
		for _, item := range p.Items {
			g := item.Game
			var r roster.Registration
			if json.Unmarshal(g.MyRegistration, &r) != nil || item.Overlaps == nil || len(item.Overlaps) != 0 ||
				g.ArchivedAt == nil || g.Actions != (games.Actions{}) || string(g.Result) != "null" {
				t.Fatal(body)
			}
			switch g.ID {
			case main:
				if r.ID != rejoined || r.Status != "MAIN" || !g.CanEditResult {
					t.Fatal(body)
				}
			case reserve:
				if r.ID != waiting || r.Status != "WAITLIST" || r.Position == nil || *r.Position != 2 || g.CanEditResult {
					t.Fatal(body)
				}
			case cancelled:
				if r.ID != lastLeft || r.Status != "LEFT" || g.CanEditResult || g.CancellationReason == nil || *g.CancellationReason != "Площадка закрыта" {
					t.Fatal(body)
				}
			default:
				t.Fatal(body)
			}
		}
		var d games.Detail
		if body := get(t, north+cancelled, &d); d.Snapshot == nil || d.Lineup != nil || d.Management != nil ||
			!strings.Contains(body, lastLeft) || strings.Contains(body, "Новое имя") || len(d.Snapshot.Lineup.Main) != 0 {
			t.Fatal(body)
		}
	})
	t.Run("public lists hide LEFT and ignore schedule filters", func(t *testing.T) {
		var p gamesPage
		body := get(t, all+"&available=true&notJoined=true", &p)
		if len(p.Items) != 4 || p.Items[0].ID != cancelled || string(p.Items[0].MyRegistration) != "null" ||
			p.Items[1].ID != captain || !p.Items[1].CanEditResult || strings.Contains(body, lastLeft) || strings.Contains(body, "Новое") {
			t.Fatal(body)
		}
		var d games.Detail
		if body := get(t, bridges+captain, &d); !d.Game.CanEditResult || d.Game.Captain == nil || d.Game.Captain.DisplayName != "Дима" {
			t.Fatal(body)
		}
		for _, path := range []string{"/api/v1/me/games", "/api/v1/games"} {
			if body := get(t, path, new(any)); body != `{"items":[],"nextCursor":null}` {
				t.Fatal(body)
			}
		}
	})
	t.Run("descending cursor across teams at the same microsecond", func(t *testing.T) {
		for _, path := range []string{mine, all} {
			path += "&limit=1&from=" + start.Format(time.RFC3339Nano) + "&to=" + start.Add(time.Hour).Format(time.RFC3339Nano)
			for i, id := range []string{max(main, reserve), min(main, reserve)} {
				var p gamesPage
				if strings.HasPrefix(path, mine) {
					var personal personalPage
					get(t, path, &personal)
					for _, item := range personal.Items {
						p.Items = append(p.Items, item.Game)
					}
					p.NextCursor = personal.NextCursor
				} else {
					get(t, path, &p)
				}
				if len(p.Items) != 1 || p.Items[0].ID != id || (p.NextCursor == nil) != (i == 1) {
					t.Fatalf("%s: %+v", path, p)
				}
				if p.NextCursor != nil {
					path += "&cursor=" + *p.NextCursor
				}
			}
		}
	})
	t.Run("team filter and current authority are independent of historical captain", func(t *testing.T) {
		var personal personalPage
		get(t, mine+"&teamId="+testutil.Bridges, &personal)
		if len(personal.Items) != 1 || personal.Items[0].Game.ID != reserve {
			t.Fatalf("personal team filter: %+v", personal)
		}
		// A membership break invalidates the old assignment even after a return.
		exec(`UPDATE team_member SET revoked_version=version+1, version=version+1, revoked_before=$3
			WHERE team_id=$1 AND user_id=$2`, testutil.Bridges, testutil.Dima, clock)
		var shared gamesPage
		body := get(t, all+"&teamId="+testutil.Bridges, &shared)
		if len(shared.Items) != 2 || shared.Items[0].ID != captain || shared.Items[0].CanEditResult ||
			shared.Items[1].ID != reserve || shared.Items[1].CanEditResult {
			t.Fatal(body)
		}
		var detail games.Detail
		body = get(t, bridges+captain, &detail)
		if detail.Game.CanEditResult || detail.Game.Captain == nil || detail.Game.Captain.DisplayName != "Дима" {
			t.Fatal(body)
		}
	})
	t.Run("leaving a chat revokes both feeds and detail without rewriting the snapshot", func(t *testing.T) {
		var before games.Detail
		get(t, bridges+reserve, &before)
		var personal personalPage
		var shared gamesPage
		get(t, mine+"&limit=1", &personal)
		get(t, all+"&limit=1", &shared)
		if personal.NextCursor == nil || shared.NextCursor == nil {
			t.Fatal("expected more games")
		}
		members.leftBridges = true
		for _, path := range []string{all, mine} {
			cursor := shared.NextCursor
			if path == mine {
				cursor = personal.NextCursor
			}
			body := get(t, path+"&limit=1&cursor="+*cursor, new(any))
			if strings.Contains(body, testutil.Bridges) || !strings.Contains(body, main) || !strings.Contains(body, `"nextCursor":null`) {
				t.Fatal(body)
			}
			checkError(t, gameCall(c, "GET", path+"&teamId="+testutil.Bridges, "", ""), 404, "NOT_FOUND")
		}
		checkError(t, gameCall(c, "GET", bridges+reserve, "", ""), 404, "NOT_FOUND")
		c = login(`{"id":5000000004,"first_name":"Ева"}`, "bridges")
		var after games.Detail
		body := get(t, bridges+reserve, &after)
		if after.Game.CanEditResult || after.Game.TeamName != "Мосты" || after.Snapshot == nil ||
			!reflect.DeepEqual(before.Snapshot, after.Snapshot) || len(after.Snapshot.Lineup.Main) != 1 ||
			len(after.Snapshot.Lineup.Waitlist) != 2 || after.Snapshot.Lineup.Waitlist[1].DisplayName != "Дима" ||
			after.Snapshot.Lineup.Waitlist[1].RegistrationID != waiting || after.Snapshot.Lineup.Main[0].DisplayName != "Гость 1" {
			t.Fatal(body)
		}
		get(t, all, &shared)
		if len(shared.Items) != 2 || shared.Items[0].CanEditResult || shared.Items[1].CanEditResult {
			t.Fatal("administrator without a captain assignment can edit results")
		}
	})
}
