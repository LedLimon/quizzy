package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/LedLimon/quizzy/backend/internal/app"
	"github.com/LedLimon/quizzy/backend/internal/booking"
	"github.com/LedLimon/quizzy/backend/internal/config"
	"github.com/LedLimon/quizzy/backend/internal/games"
	"github.com/LedLimon/quizzy/backend/internal/roster"
	"github.com/LedLimon/quizzy/backend/internal/storage"
	"github.com/LedLimon/quizzy/backend/internal/teams"
	"github.com/LedLimon/quizzy/backend/internal/telegram"
	"github.com/LedLimon/quizzy/backend/internal/testutil"
)

const (
	north   = "/api/v1/teams/" + testutil.North
	bridges = "/api/v1/teams/" + testutil.Bridges
)

type management struct {
	pool                                                 *pgxpool.Pool
	now                                                  time.Time
	captain, admin, julia, peter, eva                    client
	start, captainID, adminID, juliaID, peterID, otherID string
	absent, offline                                      bool
}

func managementAPI(t *testing.T) *management {
	t.Helper()
	pool, err := storage.Open(t.Context(), testutil.Postgres(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := storage.Migrate(t.Context(), pool); err != nil {
		t.Fatal(err)
	}
	testutil.TwoTeams(t, pool)
	now := time.Now().UTC().Truncate(time.Second)
	f := &management{pool: pool, now: now, start: now.Add(48 * time.Hour).Format(time.RFC3339)}
	// Exercise the production router and session exchange. Only getChatMember
	// is simulated, and any attempt to send a message fails the test.
	transport := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = transport })
	http.DefaultTransport = botTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "api.telegram.org" || !strings.HasSuffix(r.URL.Path, "/getChatMember") {
			t.Error("unexpected outbound request")
			return nil, io.ErrUnexpectedEOF
		}
		id := r.PostFormValue("user_id")
		status := "member"
		if r.PostFormValue("chat_id") == "-1000000000001" && id == "5000000003" {
			if f.offline {
				return nil, io.ErrUnexpectedEOF
			}
			if f.absent {
				status = "left"
			}
		}
		body := fmt.Sprintf(`{"ok":true,"result":{"user":{"id":%s},"status":%q}}`, id, status)
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	anon := client{Handler: app.New(pool, config.Config{TelegramBotToken: testToken}, func() time.Time { return now })}
	login := func(n int, team string) (client, string) {
		t.Helper()
		var id string
		err := pool.QueryRow(t.Context(), `SELECT m.id FROM team_member m JOIN app_user u ON m.user_id=u.id
     JOIN team t ON t.id=m.team_id WHERE t.public_key=$1 AND u.telegram_user_id=$2`, team, 5000000000+n).Scan(&id)
		if err != nil {
			t.Fatal(err)
		}
		raw := signed(fmt.Sprintf(`{"id":%d,"first_name":"Игрок"}`, 5000000000+n), team, now)
		return anon.login(t, uuid.NewString(), raw, now.Add(time.Hour)), id
	}
	f.captain, f.captainID = login(3, "north")
	f.admin, f.adminID = login(5, "north")
	f.julia, f.juliaID = login(7, "north")
	f.peter, f.peterID = login(8, "north")
	f.eva, f.otherID = login(4, "bridges")
	return f
}

func (f *management) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := f.pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func (f *management) check(t *testing.T, sql string, args ...any) {
	t.Helper()
	var ok bool
	if err := f.pool.QueryRow(t.Context(), sql, args...).Scan(&ok); err != nil || !ok {
		t.Fatalf("invariant failed: %s (%v)", sql, err)
	}
}

func request[T any](t *testing.T, c client, method, path, body string) T {
	t.Helper()
	rec := gameCall(c, method, path, uuid.NewString(), body)
	var out T
	if (rec.Code != 200 && rec.Code != 201) || rec.Header().Get("Cache-Control") != "no-store" || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
		t.Fatalf("%s %s: %d %s", method, path, rec.Code, rec.Body)
	}
	return out
}

func (f *management) publish(t *testing.T, c client, team, captain string, capacity int, play bool) string {
	t.Helper()
	body := fmt.Sprintf(`{"joinCreator":%t,"fields":{"title":"Игра","format":"ONLINE","instructions":"В чате","startsAt":%q,"captainId":%q,"capacity":%d,"minToBook":1}}`, play, f.start, captain, capacity)
	d := request[games.Detail](t, c, "POST", team+"/games", body)
	drafts := fmt.Sprintf(`"drafts":[{"gameId":%q,"expectedVersion":1}]`, d.Game.ID)
	p := request[games.Preview](t, c, "POST", team+"/schedule/preview", "{"+drafts+"}")
	request[games.Publication](t, c, "POST", team+"/schedule/publish", "{"+drafts+`,"expectedPreviewVersion":"`+p.PreviewVersion+`"}`)
	return team + "/games/" + d.Game.ID
}

func (f *management) edit(version int, fields string) string {
	return fmt.Sprintf(`{"expectedVersion":%d,"confirmedStartsAt":%q,"fields":{%s}}`, version, f.start, fields)
}

func memberBody(id string) string { return `{"memberId":"` + id + `"}` }

func TestManagementCaptains(t *testing.T) {
	f := managementAPI(t)
	const path = north + "/members"
	type list struct {
		Items []teams.Member `json:"items"`
	}
	versions := make(map[string]int64)
	for _, m := range request[list](t, f.admin, "GET", path, "").Items {
		versions[m.MemberID] = m.Version
	}
	change := func(id, role string, version int64) string {
		return fmt.Sprintf(`{"memberId":%q,"role":%q,"expectedVersion":%d}`, id, role, version)
	}
	body := func(items ...string) string { return `{"changes":[` + strings.Join(items, ",") + "]}" }
	julia := change(f.juliaID, "CAPTAIN", versions[f.juliaID])
	peter := change(f.peterID, "CAPTAIN", versions[f.peterID])
	demote := change(f.captainID, "PLAYER", versions[f.captainID])
	batch := body(julia, peter, demote)
	for _, caller := range []client{f.captain, f.julia} {
		checkError(t, gameCall(caller, "PATCH", path, uuid.NewString(), batch), 403, "ROLE_REQUIRED")
	}
	for _, invalid := range []string{
		body(), body(julia, julia), body(julia, change(f.peterID, "ADMIN", versions[f.peterID])),
		body(julia, change(f.peterID, "CAPTAIN", 0)),
	} {
		checkError(t, gameCall(f.admin, "PATCH", path, uuid.NewString(), invalid), 422, "VALIDATION_ERROR")
	}
	for _, conflict := range []string{
		change(f.adminID, "PLAYER", versions[f.adminID]),
		change(f.otherID, "CAPTAIN", 1),
		change(f.peterID, "CAPTAIN", versions[f.peterID]+1),
	} {
		checkError(t, gameCall(f.admin, "PATCH", path, uuid.NewString(), body(julia, conflict)), 409, "VERSION_CONFLICT")
	}
	f.check(t, `SELECT role='PLAYER' AND version=$2 FROM team_member WHERE id=$1`, f.juliaID, versions[f.juliaID])
	f.check(t, `SELECT count(*)=0 FROM audit_log WHERE action='ROLE_CHANGED'`)

	// Being responsible for one game does not grant permission to start another.
	assigned := f.publish(t, f.admin, north, f.juliaID, 6, false)
	draft := fmt.Sprintf(`{"joinCreator":false,"fields":{"title":"Игра","format":"ONLINE","instructions":"В чате","startsAt":%q,"captainId":%q,"capacity":8,"minToBook":1}}`, f.start, f.juliaID)
	checkError(t, gameCall(f.julia, "POST", north+"/games", uuid.NewString(), draft), 403, "ROLE_REQUIRED")
	key := uuid.NewString()
	for range 2 {
		rec := gameCall(f.admin, "PATCH", path, key, batch)
		var result list
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &result) != nil || len(result.Items) != 3 {
			t.Fatalf("batch response: %d %s", rec.Code, rec.Body)
		}
		for i, id := range []string{f.juliaID, f.peterID, f.captainID} {
			want := []string{"CAPTAIN", "CAPTAIN", "PLAYER"}[i]
			m := result.Items[i]
			if m.MemberID != id || m.Role != want || m.Version != versions[id]+1 {
				t.Fatalf("wrong role change: %+v", m)
			}
		}
	}
	f.check(t, `SELECT count(*)=3 FROM audit_log WHERE action='ROLE_CHANGED'`)
	f.check(t, `SELECT role='ADMIN' AND version=$2 FROM team_member WHERE id=$1`, f.adminID, versions[f.adminID])
	checkError(t, gameCall(f.captain, "POST", north+"/games", uuid.NewString(), draft), 403, "ROLE_REQUIRED")
	f.publish(t, f.julia, north, f.juliaID, 8, false)
	request[list](t, f.admin, "PATCH", path, body(change(f.juliaID, "PLAYER", versions[f.juliaID]+1)))
	checkError(t, gameCall(f.julia, "POST", north+"/games", uuid.NewString(), draft), 403, "ROLE_REQUIRED")
	got := request[games.Detail](t, f.julia, "GET", assigned, "")
	if !got.Game.Actions.CanManage {
		t.Fatal("lost access to the assigned game")
	}
}

func TestManagementRoster(t *testing.T) {
	f := managementAPI(t)
	f.exec(t, "UPDATE team_member SET display_name='Саша' WHERE id IN ($1,$2)", f.juliaID, f.peterID)
	path := f.publish(t, f.captain, north, f.adminID, 2, true)
	registrations := path + "/registrations"
	list := request[struct{ Items []games.Game }](t, f.admin, "GET", north+"/manage/games?from="+f.start, "")
	if len(list.Items) != 1 || list.Items[0].Roster.MainCount != 1 || list.Items[0].Captain.MemberID != f.adminID || !list.Items[0].Actions.CanJoin {
		t.Fatalf("creator opt-in: %+v", list)
	}
	a := request[roster.RosterResult](t, f.admin, "POST", registrations, memberBody(f.juliaID))
	b := request[roster.RosterResult](t, f.admin, "POST", registrations, memberBody(f.peterID))
	guest := `{"guestName":" Гость ","invitedBy":"` + f.juliaID + `"}`
	key := uuid.NewString()
	first := gameCall(f.captain, "POST", registrations, key, guest)
	var g roster.RosterResult
	if first.Code != 200 || json.Unmarshal(first.Body.Bytes(), &g) != nil || g.Registration == nil || g.Registration.Position == nil || *g.Registration.Position != 2 {
		t.Fatalf("guest: %s", first.Body)
	}
	if replay := gameCall(f.captain, "POST", registrations, key, guest); replay.Body.String() != first.Body.String() {
		t.Fatal("duplicate guest")
	}
	checkError(t, gameCall(f.captain, "POST", registrations, key, memberBody(f.juliaID)), 409, "IDEMPOTENCY_CONFLICT")
	self := request[roster.RosterResult](t, f.peter, "PUT", registrations+"/me", "")
	if a.Registration.Status != "MAIN" || b.Registration.Status != "WAITLIST" || b.Registration.ID != self.Registration.ID || self.RosterVersion != 4 {
		t.Fatal("self-service bypassed queue")
	}
	checkError(t, gameCall(f.admin, "PATCH", path, uuid.NewString(), f.edit(2, `"waitlistEnabled":false`)), 409, "WAITLIST_NOT_EMPTY")
	checkError(t, gameCall(f.admin, "PATCH", path, uuid.NewString(), f.edit(2, `"capacity":1`)), 409, "CAPACITY_BELOW_ROSTER")
	remove := registrations + "/" + a.Registration.ID + "?reason=BY_REQUEST"
	removed := request[roster.RosterResult](t, f.admin, "DELETE", remove, "")
	if removed.Registration.Status != "LEFT" || removed.Roster.MainCount != 2 || removed.Roster.WaitingCount != 1 {
		t.Fatal(removed)
	}
	checkError(t, gameCall(f.admin, "DELETE", remove, uuid.NewString(), ""), 409, "STALE_REGISTRATION")
	d := request[games.Detail](t, f.admin, "GET", path, "")
	if *d.Lineup.Main[0].MemberID != f.captainID || d.Lineup.Main[1].RegistrationID != b.Registration.ID || d.Lineup.Main[1].DisplayName != "Саша" || d.Lineup.Waitlist[0].DisplayName != "Гость" || d.Lineup.Waitlist[0].MemberID != nil || !d.Game.WaitlistEnabled {
		t.Fatal(d.Lineup)
	}
	f.check(t, `SELECT EXISTS (SELECT FROM audit_log WHERE entity_id=$1 AND action='REGISTRATION_LEFT' AND changes->>'registrationId'=$2 AND changes->>'reason'='BY_REQUEST')`, d.Game.ID, a.Registration.ID)
	request[roster.RosterResult](t, f.admin, "POST", registrations, memberBody(f.juliaID))
	last := request[roster.RosterResult](t, f.admin, "POST", registrations, `{"guestName":"Ещё один"}`)
	expanded := request[games.Detail](t, f.admin, "PATCH", path, f.edit(2, `"capacity":4`))
	if expanded.Game.Version != 3 || expanded.Game.RosterVersion != 8 || expanded.Lineup.Main[2].RegistrationID != g.Registration.ID || *expanded.Lineup.Main[3].MemberID != f.juliaID || expanded.Lineup.Waitlist[0].RegistrationID != last.Registration.ID {
		t.Fatalf("FIFO: %+v", expanded)
	}
	f.check(t, `SELECT count(*)=3 AND bool_or(payload->>'memberId'=$2 AND payload->>'registrationId'=$3) FROM delivery_job WHERE kind='PROMOTED' AND game_id=$1`, d.Game.ID, f.juliaID, g.Registration.ID)
}

func TestManagementAccess(t *testing.T) {
	f := managementAPI(t)
	path := f.publish(t, f.captain, north, f.juliaID, 1, false)
	other := f.publish(t, f.eva, bridges, f.otherID, 1, false)
	reg := path + "/registrations"
	foreign := request[roster.RosterResult](t, f.eva, "POST", other+"/registrations", memberBody(f.otherID))
	guest := `{"guestName":"Саша"}`
	checkError(t, gameCall(client{Handler: f.julia.Handler}, "POST", reg, uuid.NewString(), guest), 401, "SESSION_EXPIRED")
	noCSRF := f.julia
	noCSRF.csrf = ""
	checkError(t, gameCall(noCSRF, "POST", reg, uuid.NewString(), guest), 403, "INVALID_CSRF")
	checkError(t, gameCall(f.captain, "GET", bridges+"/manage/games", "", ""), 403, "ROLE_REQUIRED")
	checkError(t, gameCall(f.captain, "POST", other+"/registrations", uuid.NewString(), guest), 403, "ROLE_REQUIRED")
	checkError(t, gameCall(f.captain, "POST", strings.Replace(other, bridges, north, 1)+"/registrations", uuid.NewString(), guest), 404, "NOT_FOUND")
	checkError(t, gameCall(f.captain, "DELETE", reg+"/"+foreign.Registration.ID+"?reason=OTHER", uuid.NewString(), ""), 404, "NOT_FOUND")
	checkError(t, gameCall(f.peter, "POST", reg, uuid.NewString(), guest), 403, "ROLE_REQUIRED")
	for _, body := range []string{memberBody(f.otherID), `{"guestName":"Саша","invitedBy":"` + f.otherID + `"}`} {
		checkError(t, gameCall(f.julia, "POST", reg, uuid.NewString(), body), 404, "NOT_FOUND")
	}
	for _, body := range []string{"", "null", "{}", `{"guestName":" "}`, `{"guestName":"x\u0000"}`, `{"GuestName":"x"}`, `{"guestName":"x","invitedBy":null}`, `{"guestName":"x","memberId":""}`, `{"guestName":"x","status":"MAIN"}`, `{"memberId":"` + f.juliaID + `","guestName":null}`} {
		checkError(t, gameCall(f.julia, "POST", reg, uuid.NewString(), body), 422, "VALIDATION_ERROR")
	}
	for _, q := range []string{"", "?reason=", "?reason=CHAT_LEFT", "?reason=OTHER&reason=OTHER"} {
		checkError(t, gameCall(f.julia, "DELETE", reg+"/"+foreign.Registration.ID+q, uuid.NewString(), ""), 422, "VALIDATION_ERROR")
	}
	key := uuid.NewString()
	added := gameCall(f.julia, "POST", reg, key, guest)
	if added.Code != 200 {
		t.Fatal(added.Body)
	}
	tasks := func(c client) []booking.Task {
		return request[struct{ Items []booking.Task }](t, c, "GET", north+"/tasks", "").Items
	}
	before := tasks(f.julia)
	transfer := f.edit(2, `"captainId":"`+f.peterID+`"`)
	d := request[games.Detail](t, f.julia, "PATCH", path, transfer)
	if d.Management != nil || d.Game.Actions.CanManage || d.Game.Captain.MemberID != f.peterID || d.Game.Roster.MainCount != 1 || d.Game.Roster.WaitingCount != 0 {
		t.Fatal("transfer changed roster or kept rights")
	}
	after := tasks(f.peter)
	if len(after) != 1 || len(before) != 1 || after[0].ID != before[0].ID || after[0].Version <= before[0].Version || *after[0].AssigneeID != f.peterID {
		t.Fatal(after)
	}
	checkError(t, gameCall(f.julia, "POST", reg, key, guest), 403, "ROLE_REQUIRED")
	checkError(t, gameCall(f.julia, "DELETE", reg+"/"+d.Lineup.Main[0].RegistrationID+"?reason=OTHER", uuid.NewString(), ""), 403, "ROLE_REQUIRED")
	checkError(t, gameCall(f.julia, "PATCH", path, uuid.NewString(), transfer), 404, "NOT_FOUND")
	checkError(t, gameCall(f.julia, "GET", north+"/tasks", "", ""), 403, "ROLE_REQUIRED")
	checkError(t, gameCall(f.julia, "POST", north+"/tasks/"+after[0].ID+"/resolve", uuid.NewString(), `{"expectedVersion":2,"decision":"DONE"}`), 403, "ROLE_REQUIRED")
	if d := request[games.Detail](t, f.peter, "GET", path, ""); d.Management == nil || !d.Game.Actions.CanManage || !d.Game.Actions.CanJoin {
		t.Fatal("non-playing captain")
	}
}

func TestManagementDeparture(t *testing.T) {
	for _, source := range []string{"chat_member", "getChatMember"} {
		t.Run(source, func(t *testing.T) {
			f := managementAPI(t)
			ctx := t.Context()
			path := f.publish(t, f.captain, north, f.captainID, 1, true)
			game := request[games.Detail](t, f.admin, "GET", path, "").Game
			waiter := request[roster.RosterResult](t, f.julia, "PUT", path+"/registrations/me", "")
			second := f.publish(t, f.admin, north, f.adminID, 1, true)
			reserve := request[roster.RosterResult](t, f.captain, "PUT", second+"/registrations/me", "")
			request[games.Detail](t, f.admin, "PUT", second+"/booking", `{"expectedVersion":2,"status":"DECLINED","confirmedSeats":null}`)
			other := f.publish(t, f.eva, bridges, f.otherID, 1, false)
			b := request[roster.RosterResult](t, f.captain, "PUT", other+"/registrations/me", "")
			// A future cancellation, a game in progress, a frozen roster and a draft
			// must all retain their original rows even if an active signup exists.
			f.exec(t, `WITH copies AS (
				INSERT INTO game(team_id,captain_id,title,starts_at,time_zone,details,min_to_book,capacity,
					waitlist_enabled,reminders,status)
				SELECT team_id,captain_id,kind,CASE WHEN kind='started' THEN now() ELSE starts_at END,
					time_zone,details,min_to_book,capacity,waitlist_enabled,reminders,
					CASE WHEN kind='DRAFT' THEN 'DRAFT' ELSE 'PUBLISHED' END
				FROM game CROSS JOIN unnest(ARRAY['CANCELLED','FINISHED','DRAFT','started','frozen']) kind WHERE id=$1
				RETURNING team_id,id,captain_id)
				INSERT INTO registration(team_id,game_id,member_id,added_by,status,queue_seq)
				SELECT team_id,id,captain_id,captain_id,'MAIN',1 FROM copies`, game.ID)
			f.exec(t, `UPDATE game SET roster_frozen_at=now(),roster_snapshot='{}',
				status=CASE WHEN title='frozen' THEN 'PUBLISHED' ELSE title END,
				archived_at=CASE WHEN title<>'frozen' THEN now() END
				WHERE team_id=$1 AND title IN ('CANCELLED','FINISHED','frozen')`, testutil.North)
			f.offline = true
			checkError(t, gameCall(f.captain, "GET", path, "", ""), 503, "MEMBERSHIP_UNAVAILABLE")
			f.offline = false
			f.check(t, `SELECT active AND role='CAPTAIN' AND (SELECT status='WAITLIST' FROM registration WHERE id=$2) FROM team_member WHERE id=$1`, f.captainID, waiter.Registration.ID)
			if source == "chat_member" {
				u := telegram.Updates{Pool: f.pool}
				handler := u.Webhook("local-test")
				body := fmt.Sprintf(`{"update_id":42,"chat_member":{"chat":{"id":-1000000000001,"type":"supergroup"},"date":%d,"new_chat_member":{"user":{"id":5000000003},"status":"left"}}}`, time.Now().Unix())
				for i := range 2 {
					r := httptest.NewRequest("POST", "https://example.org/telegram/webhook", strings.NewReader(body))
					r.Header.Set("X-Telegram-Bot-Api-Secret-Token", "local-test")
					w := httptest.NewRecorder()
					handler.ServeHTTP(w, r)
					if w.Code != 200 {
						t.Fatal(w.Code)
					}
					if worked, err := u.ProcessOne(ctx); err != nil || worked != (i == 0) {
						t.Fatalf("inbox %v %v", worked, err)
					}
				}
			} else {
				f.absent = true
				// A failed notification insert must roll back both games and
				// the revocation, so the negative check can be retried.
				f.exec(t, "ALTER TABLE delivery_job ADD CONSTRAINT fail_promotion CHECK (kind<>'PROMOTED') NOT VALID")
				checkError(t, gameCall(f.captain, "GET", path, "", ""), 500, "INTERNAL_ERROR")
				f.exec(t, "ALTER TABLE delivery_job DROP CONSTRAINT fail_promotion")
				f.check(t, `SELECT active AND role='CAPTAIN' AND NOT EXISTS (
					SELECT FROM registration WHERE member_id=$1 AND status='LEFT') FROM team_member WHERE id=$1`, f.captainID)
			}
			checkError(t, gameCall(f.captain, "GET", path, "", ""), 404, "NOT_FOUND")
			checkError(t, gameCall(f.captain, "GET", north+"/manage/games", "", ""), 404, "NOT_FOUND")
			f.check(t, `SELECT NOT active AND role='PLAYER' AND
				(SELECT count(*)=5 FROM registration WHERE member_id=$1 AND status='MAIN') AND
				(SELECT status='LEFT' FROM registration WHERE member_id=$1 AND game_id=$2) AND
				(SELECT status='MAIN' FROM registration WHERE id=$3) AND
				(SELECT status='LEFT' FROM registration WHERE id=$4) AND
				(SELECT count(*)=1 FROM delivery_job WHERE kind='PROMOTED' AND game_id=$2)
				FROM team_member WHERE id=$1`, f.captainID, game.ID, waiter.Registration.ID, reserve.Registration.ID)
			if d := request[games.Detail](t, f.captain, "GET", other, ""); len(d.Lineup.Main) != 1 || d.Lineup.Main[0].RegistrationID != b.Registration.ID || d.Management != nil {
				t.Fatal("second team changed")
			}
			d := request[games.Detail](t, f.admin, "GET", path, "")
			if d.Game.Captain != nil || len(d.Lineup.Main) != 1 || *d.Lineup.Main[0].MemberID != f.juliaID {
				t.Fatal(d)
			}
			tasks := request[struct{ Items []booking.Task }](t, f.admin, "GET", north+"/tasks", "").Items
			if len(tasks) != 3 {
				t.Fatalf("expected BOOK_NOW, NO_CAPTAIN and the other game's BOOKING_DECLINED, got %+v", tasks)
			}
			for _, task := range tasks {
				if task.GameID == nil || (*task.GameID != game.ID && *task.GameID != reserve.GameID) ||
					task.AssigneeID == nil || *task.AssigneeID != f.adminID || task.Message == "" {
					t.Fatal(task)
				}
			}
			checkError(t, gameCall(f.admin, "PATCH", path, uuid.NewString(), f.edit(2, `"capacity":3`)), 409, "VERSION_CONFLICT")
			request[games.Detail](t, f.admin, "PATCH", path, f.edit(int(d.Game.Version), `"captainId":"`+f.peterID+`"`))
			tasks = request[struct{ Items []booking.Task }](t, f.peter, "GET", north+"/tasks", "").Items
			if len(tasks) != 1 || tasks[0].Kind != "BOOK_NOW" || *tasks[0].AssigneeID != f.peterID {
				t.Fatal(tasks)
			}
		})
	}
}

func TestCaptainDeparturePerGame(t *testing.T) {
	f := managementAPI(t)
	ctx := t.Context()
	f.exec(t, "UPDATE team_member SET display_name='Юля' WHERE id=$1", f.juliaID)
	f.exec(t, "UPDATE team_member SET display_name='Петя' WHERE id=$1", f.peterID)
	// A grant must still work for a player who left and rejoined before signup.
	f.exec(t, "UPDATE team_member SET version=4,revoked_version=3,revoked_before=now()-interval '1 day' WHERE id=$1", f.peterID)
	first := f.publish(t, f.captain, north, f.captainID, 4, false)
	second := f.publish(t, f.captain, north, f.captainID, 3, false)
	signup := func(path string, c client) {
		t.Helper()
		request[roster.RosterResult](t, c, "PUT", path+"/registrations/me", "")
	}
	signup(first, f.julia)
	signup(first, f.captain)
	request[roster.RosterResult](t, f.admin, "POST", first+"/registrations", `{"guestName":"Гость"}`)
	signup(first, f.peter)
	signup(second, f.julia)
	signup(second, f.peter)
	signup(second, f.captain)
	// The captain is last. The promoted reserve must not jump ahead of Julia.
	signup(second, f.admin)
	type list struct{ Items []booking.Task }
	before := request[list](t, f.captain, "GET", north+"/tasks", "").Items
	if len(before) != 2 {
		t.Fatal(before)
	}
	for range 2 {
		if err := pgx.BeginFunc(ctx, f.pool, func(tx pgx.Tx) error {
			return teams.MembershipChange(ctx, tx, -1000000000001, testutil.DimaTelegram, f.now.Unix(), 42, false)
		}); err != nil {
			t.Fatal(err)
		}
	}
	renderer := games.Service{Pool: f.pool, Access: teams.Access{Now: time.Now}}
	for _, tc := range []struct {
		path, member, name string
		successor, other   client
	}{
		{first, f.peterID, "Петя", f.peter, f.julia},
		{second, f.juliaID, "Юля", f.julia, f.peter},
	} {
		d := request[games.Detail](t, tc.successor, "GET", tc.path, "")
		g := d.Game
		if g.Captain == nil || g.Captain.MemberID != tc.member || g.Version != 3 || g.RosterVersion != 5 ||
			g.Roster.MainCount != 3 || g.Roster.WaitingCount != 0 || !g.Actions.CanManage || d.Management == nil {
			t.Fatalf("incorrect succession: %+v", g)
		}
		if request[games.Detail](t, tc.other, "GET", tc.path, "").Management != nil {
			t.Fatal("successor controls another game")
		}
		tasks := request[list](t, tc.successor, "GET", north+"/tasks", "").Items
		if len(tasks) != 1 || tasks[0].Kind != "BOOK_NOW" || tasks[0].GameID == nil || *tasks[0].GameID != g.ID ||
			tasks[0].AssigneeID == nil || *tasks[0].AssigneeID != tc.member ||
			(tasks[0].ID != before[0].ID && tasks[0].ID != before[1].ID) {
			t.Fatalf("booking task not transferred: %+v", tasks)
		}
		var publication string
		err := f.pool.QueryRow(ctx, `SELECT publication_id FROM delivery_job WHERE game_id=$1
			AND kind='REFRESH_PIN' AND payload->>'reason'='CAPTAIN_LEFT'`, g.ID).Scan(&publication)
		if err != nil {
			t.Fatal(err)
		}
		pin, err := renderer.RenderPin(ctx, testutil.North, &publication)
		if err != nil || !strings.Contains(pin.PreviewText, "Капитан "+tc.name) {
			t.Fatalf("publication after departure: %s (%v)", pin.PreviewText, err)
		}
		f.check(t, `SELECT role='PLAYER' AND current_captain(g,m) AND g.captain_member_version=m.version
			AND g.captain_assigned_at IS NOT NULL AND g.next_seq=5
			FROM game g JOIN team_member m ON m.team_id=g.team_id AND m.id=$2 WHERE g.id=$1`, g.ID, tc.member)
	}
	f.check(t, `SELECT count(*)=2 FROM delivery_job WHERE kind='REFRESH_PIN' AND payload->>'reason'='CAPTAIN_LEFT'`)
	f.check(t, `SELECT count(*)=2 FROM audit_log a JOIN game g ON g.id=a.entity_id
		WHERE a.action='CAPTAIN_LEFT' AND a.changes->>'previousCaptainId'=$1
		AND a.changes->>'captainId'=g.captain_id::text`, f.captainID)
}

func TestManagementConcurrentEditors(t *testing.T) {
	f := managementAPI(t)
	path := f.publish(t, f.captain, north, f.juliaID, 1, false)
	start := make(chan struct{})
	results := make(chan *httptest.ResponseRecorder, 2)
	for i, c := range []client{f.julia, f.admin} {
		go func() {
			<-start
			fields := fmt.Sprintf(`"capacity":%d,"note":"Редактор %d"`, i+2, i+2)
			results <- gameCall(c, "PATCH", path, uuid.NewString(), f.edit(2, fields))
		}()
	}
	close(start)
	a, b := <-results, <-results
	if a.Code == 409 {
		a, b = b, a
	}
	checkError(t, b, 409, "VERSION_CONFLICT")
	var winner games.Detail
	got := request[games.Detail](t, f.admin, "GET", path, "")
	if a.Code != 200 || json.Unmarshal(a.Body.Bytes(), &winner) != nil || got.Game.Version != 3 || got.Management.Capacity != winner.Management.Capacity || *got.Game.Note != fmt.Sprintf("Редактор %d", got.Management.Capacity) {
		t.Fatalf("lost edit: %d %s %+v", a.Code, a.Body, got)
	}
	f.check(t, `SELECT count(*)=1 FROM audit_log WHERE entity_id=$1 AND action='GAME_EDITED'`, got.Game.ID)
}

func TestManagementDelayedJoin(t *testing.T) {
	f := managementAPI(t)
	ctx := t.Context()
	at := time.Now().UTC().Truncate(time.Second)
	old := f.publish(t, f.admin, north, f.adminID, 2, false)
	fresh := f.publish(t, f.admin, north, f.adminID, 2, false)
	first := request[roster.RosterResult](t, f.julia, "PUT", old+"/registrations/me", "")
	next := request[roster.RosterResult](t, f.julia, "PUT", fresh+"/registrations/me", "")
	// A callback may be processed before the join update for the same second.
	f.exec(t, "UPDATE team_member SET verified_at=$2 WHERE id=$1", f.juliaID, at.Add(100*time.Millisecond))
	f.exec(t, "UPDATE registration SET joined_at=$2 WHERE id=$1", first.Registration.ID, at.Add(-time.Second))
	f.exec(t, "UPDATE registration SET joined_at=$2 WHERE id=$1", next.Registration.ID, at.Add(200*time.Millisecond))
	tx, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if err := teams.MembershipChange(ctx, tx, -1000000000001, 5000000007, at.Unix(), 100, true); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	f.check(t, "SELECT status='LEFT' FROM registration WHERE id=$1", first.Registration.ID)
	f.check(t, "SELECT status='MAIN' FROM registration WHERE id=$1", next.Registration.ID)
}

func TestManagementBookingAndFreeze(t *testing.T) {
	f := managementAPI(t)
	path := f.publish(t, f.captain, north, f.adminID, 2, false)
	reg := path + "/registrations"
	a := request[roster.RosterResult](t, f.admin, "POST", reg, memberBody(f.juliaID))
	b := request[roster.RosterResult](t, f.admin, "POST", reg, memberBody(f.peterID))
	guest := `{"guestName":"Гость"}`
	waiting := request[roster.RosterResult](t, f.admin, "POST", reg, guest)
	confirmed := request[games.Detail](t, f.admin, "PUT", path+"/booking", `{"expectedVersion":2,"status":"CONFIRMED","confirmedSeats":1}`)
	if confirmed.Game.Roster.MainCount != 2 || confirmed.Game.Roster.Capacity != 1 || confirmed.Management.Capacity != 2 || len(confirmed.Lineup.Waitlist) != 1 {
		t.Fatalf("late booking changed the lineup: %+v", confirmed)
	}
	extra := request[roster.RosterResult](t, f.admin, "POST", reg, guest)
	if extra.Registration.Status != "WAITLIST" || *extra.Registration.Position != 2 {
		t.Fatal(extra)
	}
	request[roster.RosterResult](t, f.admin, "DELETE", reg+"/"+extra.Registration.ID+"?reason=DUPLICATE", "")
	checkError(t, gameCall(f.admin, "DELETE", reg+"/"+a.Registration.ID+"?reason=SEAT_CONFLICT", uuid.NewString(), ""), 422, "VALIDATION_ERROR")
	left := request[roster.RosterResult](t, f.admin, "DELETE", reg+"/"+a.Registration.ID+"?reason=BY_REQUEST", "")
	f.check(t, `SELECT NOT EXISTS (SELECT FROM delivery_job WHERE kind='SEAT_REMOVED' AND game_id=$1)`, a.GameID)
	if left.Roster.MainCount != 1 || left.Roster.WaitingCount != 1 {
		t.Fatal(left)
	}
	request[games.Detail](t, f.admin, "PUT", path+"/booking", `{"expectedVersion":3,"status":"DECLINED","confirmedSeats":null}`)
	left = request[roster.RosterResult](t, f.admin, "DELETE", reg+"/"+b.Registration.ID+"?reason=OTHER", "")
	if left.Roster.MainCount != 0 || left.Roster.WaitingCount != 1 {
		t.Fatal(left)
	}
	checkError(t, gameCall(f.admin, "POST", reg, uuid.NewString(), guest), 409, "SIGNUP_CLOSED")
	reopened := request[games.Detail](t, f.admin, "PUT", path+"/booking", `{"expectedVersion":4,"status":"REQUESTED","confirmedSeats":null}`)
	if len(reopened.Lineup.Main) != 1 || reopened.Lineup.Main[0].RegistrationID != waiting.Registration.ID {
		t.Fatal(reopened.Lineup)
	}
	d := request[games.Detail](t, f.admin, "PATCH", path, f.edit(5, `"waitlistEnabled":false,"capacity":1`))
	if d.Game.WaitlistEnabled {
		t.Fatal("empty waitlist not disabled")
	}
	checkError(t, gameCall(f.admin, "POST", reg, uuid.NewString(), guest), 409, "GAME_FULL")
	for _, change := range []string{
		"starts_at=now()-interval '1 minute'",
		"starts_at=now()+interval '1 day',roster_frozen_at=now(),roster_snapshot='{}'",
		"status='CANCELLED',archived_at=now()",
	} {
		f.exec(t, "UPDATE game SET "+change+" WHERE id=$1", d.Game.ID)
		checkError(t, gameCall(f.admin, "POST", reg, uuid.NewString(), guest), 409, "SIGNUP_CLOSED")
		checkError(t, gameCall(f.admin, "DELETE", reg+"/"+waiting.Registration.ID+"?reason=OTHER", uuid.NewString(), ""), 409, "SIGNUP_CLOSED")
		checkError(t, gameCall(f.admin, "PATCH", path, uuid.NewString(), f.edit(6, `"capacity":3`)), 409, "INVALID_STATE")
	}
	f.check(t, `SELECT version=6 AND roster_version=$2 AND (SELECT status='MAIN' FROM registration WHERE id=$3) FROM game WHERE id=$1`, d.Game.ID, d.Game.RosterVersion, waiting.Registration.ID)
}

// The setup probe reports a missing app administrator and verifies the
// Telegram administrator who can recover the team.
type recoveryProbe struct{}

func (recoveryProbe) IsMember(_ context.Context, chatID, userID int64) (bool, error) {
	return !(chatID == -1000000000001 && userID == 5000000005), nil
}
func (recoveryProbe) CheckSetup(_ context.Context, chatID, userID int64) (teams.SetupInfo, error) {
	if chatID != -1000000000001 || userID != 5000000007 {
		return teams.SetupInfo{}, teams.ErrRoleRequired
	}
	return teams.SetupInfo{Title: "Север", Name: "Юля"}, nil
}

func TestManagementAdminRecovery(t *testing.T) {
	f := managementAPI(t)
	path := f.publish(t, f.captain, north, f.adminID, 1, false)
	request[roster.RosterResult](t, f.captain, "POST", path+"/registrations", memberBody(f.peterID))
	vacant := f.publish(t, f.captain, north, f.adminID, 1, false)
	request[roster.RosterResult](t, f.captain, "POST", vacant+"/registrations", `{"guestName":"Гость"}`)
	// /setup discovers the missed departure of a non-playing captain.
	connector := teams.Connector{Pool: f.pool, Telegram: recoveryProbe{}, Now: time.Now}
	plan, err := connector.PrepareSetup(t.Context(), -1000000000001, 5000000007)
	if err != nil {
		t.Fatal(err)
	}
	checkError(t, gameCall(f.admin, "GET", path, "", ""), 404, "NOT_FOUND")
	d := request[games.Detail](t, f.peter, "GET", path, "")
	if d.Game.Captain == nil || d.Game.Captain.MemberID != f.peterID || d.Management == nil || d.Game.RosterVersion != 1 {
		t.Fatalf("non-playing captain's game did not pass to the first player: %+v", d.Game)
	}
	f.check(t, `SELECT count(*)=2 AND bool_and(assignee_id IS NULL) FROM captain_task
		WHERE status='OPEN' AND game_id<>$1`, d.Game.ID)
	if request[games.Detail](t, f.captain, "GET", path, "").Management == nil {
		t.Fatal("team captain lost access after succession")
	}
	if err := pgx.BeginFunc(t.Context(), f.pool, func(tx pgx.Tx) error {
		_, err := plan.Apply(t.Context(), tx)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	d = request[games.Detail](t, f.julia, "GET", vacant, "")
	if d.Game.Captain != nil || d.Management == nil || d.Game.RosterVersion != 1 || d.Game.Roster.MainCount != 1 {
		t.Fatal(d)
	}
	tasks := request[struct{ Items []booking.Task }](t, f.julia, "GET", north+"/tasks", "").Items
	if len(tasks) != 3 {
		t.Fatal(tasks)
	}
	for _, task := range tasks {
		if task.GameID == nil {
			t.Fatal(task)
		}
		want := f.juliaID
		if *task.GameID != d.Game.ID {
			want = f.peterID
		}
		if task.AssigneeID == nil || *task.AssigneeID != want {
			t.Fatal(task)
		}
	}
	f.check(t, `SELECT count(*)=1 FROM audit_log WHERE action='ADMIN_RECOVERED' AND entity_id=$1`, f.juliaID)
}
