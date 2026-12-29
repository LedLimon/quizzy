package booking_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/LedLimon/quizzy/backend/internal/api"
	"github.com/LedLimon/quizzy/backend/internal/booking"
	"github.com/LedLimon/quizzy/backend/internal/games"
	"github.com/LedLimon/quizzy/backend/internal/identity"
	"github.com/LedLimon/quizzy/backend/internal/roster"
	"github.com/LedLimon/quizzy/backend/internal/storage"
	"github.com/LedLimon/quizzy/backend/internal/teams"
	"github.com/LedLimon/quizzy/backend/internal/testutil"
)

const team = "/api/v1/teams/" + testutil.North

type members struct{}

func (members) IsMember(context.Context, int64, int64) (bool, error) { return true, nil }

type fixture struct {
	pool     *pgxpool.Pool
	mux      *http.ServeMux
	sessions identity.Sessions
	session  identity.Session
	roster   roster.Service
}

func setup(t *testing.T) fixture {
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
	access := teams.Access{Pool: pool, Members: members{}, Now: time.Now}
	s := identity.Sessions{Pool: pool, Now: time.Now, Teams: access, BotToken: testutil.BotToken}
	mux := http.NewServeMux()
	api.RegisterManagement(mux, s)
	api.RegisterGames(mux, s, games.Service{Pool: pool, Access: access})
	f := fixture{pool: pool, mux: mux, sessions: s, roster: roster.Service{DB: pool, Access: access}}
	return f.login(t, testutil.DimaTelegram)
}

func (f fixture) login(t *testing.T, id int64) fixture {
	t.Helper()
	raw := testutil.SignedLaunch(fmt.Sprintf(`{"id":%d,"first_name":"Игрок"}`, id), "", time.Now())
	s, err := f.sessions.Login(t.Context(), raw, uuid.NewString(), "/api/v1/auth/telegram")
	if err != nil {
		t.Fatal(err)
	}
	f.session = s
	return f
}

func (f fixture) request(method, path, key, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.AddCookie(&http.Cookie{Name: "quizzy_session", Value: f.session.Token})
	r.Header.Set("X-CSRF-Token", f.session.CSRF)
	r.Header.Set("Idempotency-Key", key)
	w := httptest.NewRecorder()
	f.mux.ServeHTTP(w, r)
	return w
}

func (f fixture) call(t *testing.T, method, path, body string, status int, dest any) {
	t.Helper()
	w := f.request(method, path, uuid.NewString(), body)
	if w.Code != status || dest != nil && json.Unmarshal(w.Body.Bytes(), dest) != nil {
		t.Fatalf("%s %s: want %d, got %d %s", method, path, status, w.Code, w.Body)
	}
}

func (f fixture) publish(t *testing.T, capacity int) string {
	t.Helper()
	var d games.Detail
	start := time.Now().Add(48 * time.Hour).UTC().Format(time.RFC3339)
	f.call(t, "POST", team+"/games", fmt.Sprintf(`{"fields":{"title":"Квиз","startsAt":%q,"format":"ONLINE",
		"instructions":"Встреча в чате","organizerUrl":"https://example.org/quiz","minToBook":4,"capacity":%d},"joinCreator":false}`, start, capacity), 201, &d)
	batch := `"drafts":[{"gameId":"` + d.Game.ID + `","expectedVersion":1}]`
	var preview games.Preview
	f.call(t, "POST", team+"/schedule/preview", "{"+batch+"}", 200, &preview)
	f.call(t, "POST", team+"/schedule/publish", "{"+batch+`,"expectedPreviewVersion":"`+preview.PreviewVersion+`"}`, 200, nil)
	return d.Game.ID
}

func command(id string, player int) roster.Command {
	user := fmt.Sprintf("00000000-0000-4000-8000-%012d", player)
	return roster.Command{Caller: roster.Callback(user), TeamID: testutil.North, GameID: id, Key: uuid.NewString()}
}

func (f fixture) join(t *testing.T, id string, player int) *roster.Registration {
	t.Helper()
	r, err := f.roster.Join(t.Context(), roster.JoinCommand{Command: command(id, player)})
	if err != nil {
		t.Fatal(err)
	}
	return r.Registration
}

func (f fixture) leave(t *testing.T, id string, player int, reg *roster.Registration) roster.RosterResult {
	t.Helper()
	r, err := f.roster.Leave(t.Context(), roster.LeaveCommand{Command: command(id, player), RegistrationID: reg.ID})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func (f fixture) closed(t *testing.T, id string) {
	t.Helper()
	for _, cmd := range []roster.JoinCommand{
		{Command: command(id, 17)},
		{Command: command(id, 3), Add: &roster.Addition{GuestName: "Гость"}},
	} {
		if _, err := f.roster.Join(t.Context(), cmd); !errors.Is(err, roster.ErrClosed) {
			t.Fatalf("signup during pause: %v", err)
		}
	}
}

func (f fixture) detail(t *testing.T, id string) games.Detail {
	t.Helper()
	var d games.Detail
	f.call(t, "GET", team+"/games/"+id, "", 200, &d)
	return d
}

func (f fixture) set(t *testing.T, id string, version int, status, seats string) games.Detail {
	t.Helper()
	var d games.Detail
	body := fmt.Sprintf(`{"expectedVersion":%d,"status":%q,"confirmedSeats":%s}`, version, status, seats)
	f.call(t, "PUT", team+"/games/"+id+"/booking", body, 200, &d)
	if d.Game.BookingStatus != status || d.Game.Version != int64(version+1) || d.Management == nil || d.Management.BookingUpdatedAt == nil || d.Management.BookingUpdatedBy == nil {
		t.Fatalf("booking change: %+v", d)
	}
	return d
}

func (f fixture) patch(t *testing.T, id, fields string, status int) games.Detail {
	t.Helper()
	d := f.detail(t, id)
	body := fmt.Sprintf(`{"expectedVersion":%d,"confirmedStartsAt":%q,"fields":{%s}}`, d.Game.Version, d.Game.Conditions.StartsAt.Format(time.RFC3339), fields)
	var result games.Detail
	f.call(t, "PATCH", team+"/games/"+id, body, status, &result)
	return result
}

func (f fixture) tasks(t *testing.T) []booking.Task {
	t.Helper()
	var result struct{ Items []booking.Task }
	f.call(t, "GET", team+"/tasks", "", 200, &result)
	if result.Items == nil {
		t.Fatal("expected an array of tasks")
	}
	return result.Items
}

func (f fixture) task(t *testing.T, id, kind string) booking.Task {
	t.Helper()
	var found booking.Task
	for _, task := range f.tasks(t) {
		if task.GameID == nil || *task.GameID != id {
			continue
		}
		if found.ID != "" || task.Kind != kind || task.TeamID != testutil.North || task.Status != "OPEN" || task.Decisions == nil || task.Message == "" || task.AssigneeID == nil {
			t.Fatalf("expected only %q, got %+v", kind, task)
		}
		found = task
	}
	if found.Kind != kind {
		t.Fatalf("missing %s", kind)
	}
	return found
}

func (f fixture) check(t *testing.T, id, query string) {
	t.Helper()
	var ok bool
	if err := f.pool.QueryRow(t.Context(), query, id).Scan(&ok); err != nil || !ok {
		t.Fatalf("database check failed: %v\n%s", err, query)
	}
}

func TestThreshold(t *testing.T) {
	f := setup(t)
	t.Run("A09 one signal per cycle and no booking on reading the link", func(t *testing.T) {
		id := f.publish(t, 8)
		for _, p := range []int{7, 8, 10} {
			f.join(t, id, p)
		}
		f.task(t, id, "")
		fourth := f.join(t, id, 11)
		first := f.task(t, id, "BOOK_NOW")
		d := f.detail(t, id)
		if d.Game.Conditions.OrganizerURL == nil || *d.Game.Conditions.OrganizerURL != "https://example.org/quiz" || len(first.Decisions) != 0 {
			t.Fatal("expected the organizer link and no direct resolution")
		}
		f.call(t, "POST", team+"/tasks/"+first.ID+"/resolve", `{"expectedVersion":1,"decision":"DONE"}`, 422, nil)
		fifth := f.join(t, id, 12)
		if task := f.task(t, id, "BOOK_NOW"); task.ID != first.ID || !strings.Contains(task.Message, "5") {
			t.Fatalf("fifth player: %+v", task)
		}
		f.leave(t, id, 12, fifth)
		f.leave(t, id, 11, fourth)
		f.task(t, id, "")
		f.join(t, id, 11)
		if f.task(t, id, "BOOK_NOW").ID == first.ID {
			t.Fatal("reused old task")
		}
		f.check(t, id, `SELECT threshold_cycle=2 AND booking_status='NOT_REQUESTED' AND booking_updated_by IS NULL
			AND (SELECT count(*) FROM captain_task WHERE game_id=$1 AND status='DISMISSED')=1
			AND (SELECT count(*) FROM delivery_job j JOIN captain_task c ON c.reason_key=j.dedupe_key
				WHERE j.game_id=$1 AND j.kind='BOOK_NOW' AND j.payload->>'taskId'=c.id::text)=2
			FROM game WHERE id=$1`)
	})

	t.Run("A10 replacement 4 to 3 to 4, then real shortfall", func(t *testing.T) {
		id := f.publish(t, 4)
		r := f.join(t, id, 7)
		second := f.join(t, id, 8)
		third := f.join(t, id, 10)
		f.join(t, id, 11)
		task := f.task(t, id, "BOOK_NOW")
		f.join(t, id, 12)
		f.leave(t, id, 7, r)
		if current := f.task(t, id, "BOOK_NOW"); current.ID != task.ID || current.Version != task.Version {
			t.Fatalf("false cycle: %+v", current)
		}
		f.set(t, id, 2, "REQUESTED", "null")
		f.task(t, id, "")
		f.join(t, id, 13)
		f.leave(t, id, 8, second)
		f.check(t, id, `SELECT threshold_cycle=1 AND NOT EXISTS (SELECT FROM captain_task WHERE game_id=$1 AND kind='LOW_ROSTER') FROM game WHERE id=$1`)
		f.leave(t, id, 10, third)
		f.task(t, id, "LOW_ROSTER")
		third = f.join(t, id, 10)
		f.task(t, id, "")
		d := f.set(t, id, 3, "CONFIRMED", "null")
		if d.Game.ConfirmedSeats != nil || d.Game.Roster.Capacity != 4 {
			t.Fatal("team booking changed the limit")
		}
		f.leave(t, id, 10, third)
		low := f.task(t, id, "LOW_ROSTER")
		if !slices.Equal(low.Decisions, []string{"DONE", "DISMISS"}) || f.detail(t, id).Game.BookingStatus != "CONFIRMED" {
			t.Fatalf("missing warning or lost booking: %+v", low)
		}
		path := team + "/tasks/" + low.ID + "/resolve"
		body := `{"expectedVersion":1,"decision":"DONE"}`
		f.call(t, "POST", path, `{"expectedVersion":2,"decision":"DONE"}`, 409, nil)
		f.call(t, "POST", path, `{"expectedVersion":1,"decision":"ACCEPT_SOURCE"}`, 422, nil)
		key := uuid.NewString()
		w := f.request("POST", path, key, body)
		var done booking.Task
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &done) != nil || done.Status != "DONE" || done.Version != 2 || f.request("POST", path, key, body).Body.String() != w.Body.String() {
			t.Fatalf("resolve replay: %d %s", w.Code, w.Body)
		}
		f.task(t, id, "")
		f.check(t, low.ID, `SELECT count(*)=1 FROM audit_log WHERE entity_id=$1 AND action='TASK_RESOLVED'`)
	})

	t.Run("A22 A27 partial offer, FIFO and protected waitlist", func(t *testing.T) {
		id := f.publish(t, 8)
		d := f.set(t, id, 2, "CONFIRMED", "6")
		if d.Game.Roster.Capacity != 6 || d.Management.Capacity != 8 || d.Game.ConfirmedSeats == nil || *d.Game.ConfirmedSeats != 6 {
			t.Fatalf("partial booking: %+v", d)
		}
		for _, p := range []int{7, 8, 10, 11, 12, 13} {
			f.join(t, id, p)
		}
		seventh := f.join(t, id, 14)
		eighth := f.join(t, id, 15)
		ninth := f.join(t, id, 16)
		if seventh.Status != "WAITLIST" || *seventh.Position != 1 {
			t.Fatal("ignored confirmed limit")
		}
		f.patch(t, id, `"waitlistEnabled":false`, 409)
		d = f.set(t, id, 3, "CONFIRMED", "null")
		if d.Game.RosterVersion != 10 || d.Game.Roster != (games.Roster{MainCount: 8, Capacity: 8, WaitingCount: 1}) ||
			d.Lineup.Main[6].RegistrationID != seventh.ID || d.Lineup.Main[7].RegistrationID != eighth.ID ||
			d.Lineup.Waitlist[0].RegistrationID != ninth.ID || !d.Game.WaitlistEnabled {
			t.Fatalf("lost FIFO: %+v", d)
		}
		f.check(t, id, `SELECT count(*)=2 FROM delivery_job WHERE game_id=$1 AND kind='PROMOTED'`)
		f.task(t, id, "")
	})

	t.Run("A21 edit minimum and promote before checking the new threshold", func(t *testing.T) {
		id := f.publish(t, 6)
		for _, p := range []int{7, 8, 10, 11} {
			f.join(t, id, p)
		}
		first := f.task(t, id, "BOOK_NOW")
		f.patch(t, id, `"minToBook":5`, 200)
		f.task(t, id, "")
		for _, p := range []int{12, 13, 14, 15, 16} {
			f.join(t, id, p)
		}
		second := f.task(t, id, "BOOK_NOW")
		d := f.patch(t, id, `"capacity":8,"minToBook":8`, 200)
		task := f.task(t, id, "BOOK_NOW")
		if first.ID == second.ID || task.ID != second.ID || !strings.Contains(task.Message, "8") ||
			d.Game.Roster != (games.Roster{MainCount: 8, Capacity: 8, WaitingCount: 1}) {
			t.Fatalf("recalculated before promotions: %+v %+v", task, d.Game.Roster)
		}
		f.check(t, id, `SELECT threshold_cycle=2 AND (SELECT count(*) FROM delivery_job WHERE game_id=$1 AND kind='PROMOTED')=2
			AND (SELECT queue_seq FROM registration WHERE game_id=$1 AND status='WAITLIST')=9 FROM game WHERE id=$1`)
	})

	t.Run("A22 late confirmation keeps all seven and admits new players to the waitlist", func(t *testing.T) {
		id := f.publish(t, 8)
		r := f.join(t, id, 7)
		for _, p := range []int{8, 10, 11, 12, 13, 14} {
			f.join(t, id, p)
		}
		before := f.detail(t, id)
		d := f.set(t, id, 2, "CONFIRMED", "6")
		f.task(t, id, "")
		sameLineup := slices.EqualFunc(d.Lineup.Main, before.Lineup.Main, func(a, b games.Participant) bool {
			return a.RegistrationID == b.RegistrationID
		})
		if !d.Game.Actions.CanJoin || d.Game.Roster != (games.Roster{MainCount: 7, Capacity: 6}) ||
			d.Game.RosterVersion != before.Game.RosterVersion || !sameLineup {
			t.Fatalf("late booking: %+v", d)
		}
		f.check(t, id, `SELECT NOT EXISTS (SELECT FROM delivery_job WHERE game_id=$1 AND kind IN ('SEAT_CONFLICT','SEAT_REMOVED'))`)
		f.patch(t, id, `"capacity":6`, 409)
		waiter := f.join(t, id, 17)
		if waiter.Status != "WAITLIST" || *waiter.Position != 1 {
			t.Fatal("late confirmation bypassed the waitlist")
		}
		if got := f.leave(t, id, 7, r); got.Roster.MainCount != 6 || got.Roster.WaitingCount != 1 || got.BookingStatus != "CONFIRMED" {
			t.Fatalf("exit: %+v", got)
		}
		f.task(t, id, "")
		f.set(t, id, 3, "CONFIRMED", "5")
		f.task(t, id, "")
		f.check(t, id, `SELECT count(*)=1 FROM registration WHERE game_id=$1 AND status='WAITLIST'`)
		d = f.set(t, id, 4, "CONFIRMED", "7")
		if len(d.Lineup.Main) != 7 || d.Lineup.Main[6].RegistrationID != waiter.ID {
			t.Fatal("seat increase did not promote the waiting player")
		}
		f.task(t, id, "")
	})

	t.Run("A23 declined then resubmitted before new arrivals", func(t *testing.T) {
		id := f.publish(t, 4)
		r := f.join(t, id, 7)
		other := f.join(t, id, 8)
		f.join(t, id, 10)
		f.join(t, id, 11)
		first := f.join(t, id, 12)
		second := f.join(t, id, 13)
		f.set(t, id, 2, "CONFIRMED", "4")
		f.set(t, id, 3, "DECLINED", "null")
		f.closed(t, id)
		f.leave(t, id, 7, r)
		f.leave(t, id, 8, other)
		d := f.detail(t, id)
		if d.Game.Actions.CanJoin || d.Game.Roster.MainCount != 2 || d.Game.Roster.WaitingCount != 2 || d.Game.ConfirmedSeats != nil {
			t.Fatalf("declined: %+v", d)
		}
		f.task(t, id, "BOOKING_DECLINED")
		d = f.set(t, id, 4, "REQUESTED", "null")
		if d.Game.Roster.MainCount != 4 || d.Game.Roster.WaitingCount != 0 || d.Lineup.Main[2].RegistrationID != first.ID ||
			d.Lineup.Main[3].RegistrationID != second.ID || f.join(t, id, 14).Status != "WAITLIST" {
			t.Fatalf("reopened: %+v", d)
		}
		f.task(t, id, "")
		f.check(t, id, `SELECT (SELECT count(*) FROM delivery_job WHERE kind='PROMOTED' AND game_id=$1)=2
			AND NOT EXISTS (SELECT FROM captain_task WHERE kind='LOW_ROSTER' AND game_id=$1)
			AND (SELECT count(*) FROM delivery_job WHERE kind='BOOKING_DECLINED' AND game_id=$1)=1`)
	})
}

func TestThresholdResolveDuringChatConflict(t *testing.T) {
	f := setup(t)
	id := f.publish(t, 8)
	f.set(t, id, 2, "REQUESTED", "null")
	low := f.task(t, id, "LOW_ROSTER")
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	hold, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Rollback(t.Context())
	// Let the access check see an active team, then block the write until
	// the migration conflict has committed.
	if _, err := hold.Exec(ctx, "SELECT id FROM team WHERE id=$1 FOR NO KEY UPDATE", testutil.North); err != nil {
		t.Fatal(err)
	}
	if _, err := hold.Exec(ctx, "SELECT id FROM captain_task WHERE id=$1 FOR UPDATE", low.ID); err != nil {
		t.Fatal(err)
	}
	result := make(chan int, 1)
	go func() {
		result <- f.request("POST", team+"/tasks/"+low.ID+"/resolve", uuid.NewString(),
			`{"expectedVersion":1,"decision":"DONE"}`).Code
	}()
	for {
		var blocked bool
		if err := f.pool.QueryRow(ctx, `SELECT EXISTS (SELECT FROM pg_stat_activity WHERE $1=ANY(pg_blocking_pids(pid)))`,
			hold.Conn().PgConn().PID()).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		if blocked {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := teams.BlockChatConflict(ctx, hold, -1000000000001, -1000000000002); err != nil {
		t.Fatal(err)
	}
	if err := hold.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if status := <-result; status != http.StatusNotFound {
		t.Fatalf("resolution after chat conflict: HTTP %d", status)
	}
	f.check(t, id, `SELECT count(*)=1 FROM captain_task WHERE game_id=$1 AND kind='LOW_ROSTER' AND status='OPEN'`)
}

func TestThresholdCommands(t *testing.T) {
	f := setup(t)
	t.Run("transfer, team isolation and permission recheck on replay", func(t *testing.T) {
		id := f.publish(t, 8)
		foreign := f.publish(t, 8)
		player := f.login(t, 5000000007)
		var member string
		if err := f.pool.QueryRow(t.Context(), "SELECT id FROM team_member WHERE user_id=$1 AND team_id=$2", "00000000-0000-4000-8000-000000000007", testutil.North).Scan(&member); err != nil {
			t.Fatal(err)
		}
		path := team + "/games/" + id + "/booking"
		body := `{"expectedVersion":3,"status":"REQUESTED","confirmedSeats":null}`
		player.call(t, "GET", team+"/tasks", "", 403, nil)
		player.call(t, "PUT", path, body, 403, nil)
		f.call(t, "PUT", "/api/v1/teams/"+testutil.Bridges+"/games/"+id+"/booking", body, 404, nil)
		f.set(t, foreign, 2, "REQUESTED", "null")
		other := f.task(t, foreign, "LOW_ROSTER")
		f.patch(t, id, `"captainId":"`+member+`"`, 200)
		player.call(t, "PUT", team+"/games/"+foreign+"/booking", body, 403, nil)
		player.call(t, "POST", team+"/tasks/"+other.ID+"/resolve", `{"expectedVersion":1,"decision":"DONE"}`, 403, nil)
		key := uuid.NewString()
		w := player.request("PUT", path, key, body)
		var d games.Detail
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &d) != nil || d.Management == nil ||
			d.Management.BookingUpdatedBy == nil || d.Management.BookingUpdatedBy.MemberID != member || !d.Game.Actions.CanManage {
			t.Fatalf("assigned captain: %d %s", w.Code, w.Body)
		}
		tasks := player.tasks(t)
		if len(tasks) != 1 || tasks[0].GameID == nil || *tasks[0].GameID != id || tasks[0].AssigneeID == nil || *tasks[0].AssigneeID != member {
			t.Fatalf("unscoped tasks: %+v", tasks)
		}
		resolve := team + "/tasks/" + tasks[0].ID + "/resolve"
		decision := `{"expectedVersion":1,"decision":"DISMISS"}`
		decisionKey := uuid.NewString()
		if w := player.request("POST", resolve, decisionKey, decision); w.Code != 200 || !strings.Contains(w.Body.String(), "DISMISSED") {
			t.Fatalf("dismiss: %d %s", w.Code, w.Body)
		}
		playerEntry := f.join(t, id, 8)
		f.task(t, id, "")
		f.leave(t, id, 8, playerEntry)
		f.task(t, id, "LOW_ROSTER")
		f.patch(t, id, `"captainId":"00000000-0000-4000-8000-000000000021"`, 200)
		if player.request("PUT", path, key, body).Code != 403 || player.request("POST", resolve, decisionKey, decision).Code != 403 {
			t.Fatal("old captain could replay")
		}
		if task := f.task(t, id, "LOW_ROSTER"); *task.AssigneeID == member {
			t.Fatal("task still assigned to former captain")
		}
	})

	t.Run("strict contract, explicit smaller team, concurrent replay and audit", func(t *testing.T) {
		id := f.publish(t, 8)
		path := team + "/games/" + id + "/booking"
		for _, body := range []string{
			`{"expectedVersion":2,"status":"NOT_REQUESTED","confirmedSeats":null}`,
			`{"expectedVersion":2,"status":"CONFIRMED"}`,
			`{"expectedVersion":2,"status":"REQUESTED","confirmedSeats":1}`,
			`{"expectedVersion":2,"status":"CONFIRMED","confirmedSeats":0}`,
			`{"expectedVersion":2,"status":"CONFIRMED","confirmedSeats":3}`,
			`{"expectedVersion":2,"status":"CONFIRMED","confirmedSeats":6,"acceptBelowMinimum":null}`,
			`{"expectedVersion":2,"status":"CONFIRMED","confirmedSeats":6,"teamId":null}`,
		} {
			f.call(t, "PUT", path, body, 422, nil)
		}
		body := `{"expectedVersion":2,"status":"CONFIRMED","confirmedSeats":3,"acceptBelowMinimum":true}`
		noCSRF := f
		noCSRF.session.CSRF = ""
		noCSRF.call(t, "PUT", path, body, 403, nil)
		key := uuid.NewString()
		results := make(chan *httptest.ResponseRecorder, 2)
		for range 2 {
			go func() { results <- f.request("PUT", path, key, body) }()
		}
		a, b := <-results, <-results
		if a.Code != 200 || b.Code != 200 || a.Body.String() != b.Body.String() {
			t.Fatalf("concurrent booking: %d %s / %d %s", a.Code, a.Body, b.Code, b.Body)
		}
		if f.request("PUT", path, key, strings.Replace(body, "3", "4", 1)).Code != 409 {
			t.Fatal("key accepted a different offer")
		}
		f.call(t, "PUT", path, body, 409, nil)
		f.patch(t, id, `"minToBook":5`, 422)
		f.check(t, id, `SELECT g.version=3 AND g.min_to_book=4 AND g.confirmed_seats=3 AND g.capacity=8
			AND (SELECT count(*) FROM audit_log l JOIN team_member m ON m.user_id=l.actor_id AND m.team_id=l.team_id
				WHERE l.entity_id=g.id AND l.action='BOOKING_CHANGED' AND l.created_at=g.booking_updated_at
					AND m.id=g.booking_updated_by AND l.changes->>'acceptBelowMinimum'='true')=1
			FROM game g WHERE id=$1`)
		for _, p := range []int{7, 8, 10} {
			f.join(t, id, p)
		}
		f.task(t, id, "")
		if _, err := f.pool.Exec(t.Context(), `UPDATE game SET starts_at=now() WHERE id=$1`, id); err != nil {
			t.Fatal(err)
		}
		f.call(t, "PUT", path, `{"expectedVersion":3,"status":"DECLINED","confirmedSeats":null}`, 409, nil)
	})

	t.Run("rollback and retry with fresh offer after refusal", func(t *testing.T) {
		id := f.publish(t, 6)
		for _, p := range []int{7, 8, 10, 11, 12, 13, 14, 15, 16} {
			f.join(t, id, p)
		}
		f.set(t, id, 2, "DECLINED", "null")
		f.patch(t, id, `"capacity":8`, 200)
		f.check(t, id, `SELECT count(*)=3 FROM registration WHERE game_id=$1 AND status='WAITLIST'`)
		path := team + "/games/" + id + "/booking"
		key := uuid.NewString()
		body := `{"expectedVersion":4,"status":"CONFIRMED","confirmedSeats":7}`
		if _, err := f.pool.Exec(t.Context(), `ALTER TABLE delivery_job ADD CONSTRAINT stop_promotion CHECK (kind<>'PROMOTED') NOT VALID`); err != nil {
			t.Fatal(err)
		}
		w := f.request("PUT", path, key, body)
		if _, err := f.pool.Exec(t.Context(), `ALTER TABLE delivery_job DROP CONSTRAINT stop_promotion`); err != nil {
			t.Fatal(err)
		}
		if w.Code != 500 {
			t.Fatalf("expected enqueue failure: %d %s", w.Code, w.Body)
		}
		f.check(t, id, `SELECT version=4 AND booking_status='DECLINED' AND roster_version=9
			AND NOT EXISTS (SELECT FROM registration WHERE game_id=$1 AND promoted_at IS NOT NULL)
			FROM game WHERE id=$1`)
		f.task(t, id, "BOOKING_DECLINED")
		w = f.request("PUT", path, key, body)
		if w.Code != 200 {
			t.Fatalf("retry after rollback: %d %s", w.Code, w.Body)
		}
		f.check(t, id, `SELECT roster_version=10 AND confirmed_seats=7
			AND (SELECT array_agg(queue_seq ORDER BY queue_seq) FROM registration WHERE game_id=$1 AND status='WAITLIST')=ARRAY[8,9]::bigint[]
			FROM game WHERE id=$1`)
		f.set(t, id, 5, "REQUESTED", "null")
		f.check(t, id, `SELECT roster_version=11 AND confirmed_seats IS NULL
			AND (SELECT count(*) FROM delivery_job WHERE game_id=$1 AND kind='PROMOTED')=2 FROM game WHERE id=$1`)
	})
}
