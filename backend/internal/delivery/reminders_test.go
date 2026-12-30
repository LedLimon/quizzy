package delivery_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/LedLimon/quizzy/backend/internal/api"
	"github.com/LedLimon/quizzy/backend/internal/delivery"
	"github.com/LedLimon/quizzy/backend/internal/games"
	"github.com/LedLimon/quizzy/backend/internal/identity"
	"github.com/LedLimon/quizzy/backend/internal/roster"
	"github.com/LedLimon/quizzy/backend/internal/storage"
	"github.com/LedLimon/quizzy/backend/internal/teams"
	"github.com/LedLimon/quizzy/backend/internal/telegram"
	"github.com/LedLimon/quizzy/backend/internal/testutil"
)

const northPath = "/api/v1/teams/" + testutil.North

type reminderClock struct {
	t        *testing.T
	pool     *pgxpool.Pool
	clock    time.Time
	sessions identity.Sessions
	games    games.Service
	mux      *http.ServeMux
	sender   delivery.NotificationSender
	posts    []string
	rejectDM bool
}

func newReminderClock(t *testing.T) *reminderClock {
	pool, err := storage.Open(t.Context(), testutil.Postgres(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := storage.Migrate(t.Context(), pool); err != nil {
		t.Fatal(err)
	}
	testutil.TwoTeams(t, pool)
	f := &reminderClock{t: t, pool: pool, clock: time.Date(2032, 1, 5, 0, 0, 0, 0, time.UTC), mux: http.NewServeMux()}
	f.exec("UPDATE team SET time_zone='Asia/Yekaterinburg' WHERE id=$1", testutil.North)
	now := func() time.Time { return f.clock }
	access := teams.Access{Pool: pool, Members: present{}, Now: now}
	f.sessions = identity.Sessions{Pool: pool, Teams: access, Now: now, BotToken: testutil.BotToken}
	f.games = games.Service{Pool: pool, Access: access}
	api.RegisterGames(f.mux, f.sessions, f.games)
	api.RegisterManagement(f.mux, f.sessions)
	client := telegram.Client{BotID: 42, Membership: telegram.Membership{Token: testutil.BotToken, Transport: f}}
	f.sender = delivery.NotificationSender{Now: now, MiniAppURL: "https://t.me/quiz_bot/demo", Send: client.SendNotification}
	return f
}

// Exercise the real Bot API encoding and response checks without a network.
func (f *reminderClock) RoundTrip(r *http.Request) (*http.Response, error) {
	chat, text := r.PostFormValue("chat_id"), r.PostFormValue("text")
	if !strings.HasSuffix(r.URL.Path, "/sendMessage") || r.PostFormValue("parse_mode") != "HTML" || !strings.Contains(text, "?startapp=north") {
		f.t.Fatal(r.URL.Path, text)
	}
	f.posts = append(f.posts, chat+" "+text)
	body := fmt.Sprintf(`{"ok":true,"result":{"message_id":77,"chat":{"id":%s},"from":{"id":42,"is_bot":true}}}`, chat)
	if f.rejectDM && !strings.HasPrefix(chat, "-") {
		body = `{"ok":false,"error_code":403,"description":"Forbidden"}`
	}
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func (f *reminderClock) exec(query string, args ...any) {
	f.t.Helper()
	if _, err := f.pool.Exec(f.t.Context(), query, args...); err != nil {
		f.t.Fatal(err)
	}
}
func (f *reminderClock) check(query string, args ...any) {
	f.t.Helper()
	var ok bool
	if err := f.pool.QueryRow(f.t.Context(), query, args...).Scan(&ok); err != nil || !ok {
		f.t.Fatal(query, err)
	}
}

func (f *reminderClock) request(user int, method, path, body, key string, want int) string {
	f.t.Helper()
	data := fmt.Sprintf(`{"id":%d,"first_name":"Игрок"}`, 5000000000+user)
	s, err := f.sessions.Login(f.t.Context(), testutil.SignedLaunch(data, "", f.clock), uuid.NewString(), "/api/v1/auth/telegram")
	if err != nil {
		f.t.Fatal(err)
	}
	req := httptest.NewRequest(method, northPath+path, strings.NewReader(body))
	req.AddCookie(&http.Cookie{Name: "quizzy_session", Value: s.Token})
	req.Header.Set("X-CSRF-Token", s.CSRF)
	req.Header.Set("Idempotency-Key", key)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	f.mux.ServeHTTP(w, req)
	if w.Code != want {
		f.t.Fatalf("%s %s: %d want %d: %s", method, path, w.Code, want, w.Body)
	}
	return w.Body.String()
}

func (f *reminderClock) call(method, path, body string, want int) string {
	f.t.Helper()
	return f.request(3, method, path, body, uuid.NewString(), want)
}
func (f *reminderClock) publish(start, fields string) string {
	f.t.Helper()
	created := f.call("POST", "/games", `{"fields":{"title":"Кино <&>","startsAt":"`+start+`",
  "format":"OFFLINE","venue":"Бар","address":"Улица, 1","note":"секрет"`+fields+`},"joinCreator":false}`, 201)
	return f.publishDraft(created)
}

func (f *reminderClock) publishDraft(created string) string {
	f.t.Helper()
	var d games.Detail
	if err := json.Unmarshal([]byte(created), &d); err != nil {
		f.t.Fatal(err)
	}
	batch := `"drafts":[{"gameId":"` + d.Game.ID + `","expectedVersion":1}]`
	preview := f.call("POST", "/schedule/preview", "{"+batch+"}", 200)
	var p games.Preview
	if err := json.Unmarshal([]byte(preview), &p); err != nil {
		f.t.Fatal(err)
	}
	f.call("POST", "/schedule/publish", "{"+batch+`,"expectedPreviewVersion":"`+p.PreviewVersion+`"}`, 200)
	return "/games/" + d.Game.ID
}

func (f *reminderClock) tick(at string, want int) string {
	f.t.Helper()
	clock, err := time.Parse(time.RFC3339, at)
	if err != nil {
		f.t.Fatal(err)
	}
	f.clock = clock
	f.posts = nil
	// Each pass starts fresh workers against the same durable queue.
	for range 2 {
		if err := f.games.ProcessBookingChecks(f.t.Context()); err != nil {
			f.t.Fatal(err)
		}
		worker := f.sender.Worker(f.pool)
		for i := 0; ; i++ {
			got, err := worker.RunOnce(f.t.Context())
			if err != nil || i > 20 {
				f.t.Fatal("drain", err)
			}
			if !got {
				break
			}
		}
	}
	if len(f.posts) != want {
		f.t.Fatalf("%s got %d calls want %d: %v", at, len(f.posts), want, f.posts)
	}
	return strings.Join(f.posts, "\n")
}

func expectText(t *testing.T, text string, parts ...string) {
	t.Helper()
	for _, part := range parts {
		if !strings.Contains(text, part) {
			t.Fatalf("missing %q in %s", part, text)
		}
	}
	if strings.Contains(text, "секрет") || strings.Contains(text, "<лёд>") {
		t.Fatal(text)
	}
}

func TestReminderClock(t *testing.T) {
	f := newReminderClock(t)
	path := f.publish("2032-01-07T14:00:00Z", `,"minToBook":3,"capacity":3`)
	id := strings.TrimPrefix(path, "/games/")
	f.check(`SELECT count(*)=1 AND min(run_at)='2032-01-07 07:00Z' FROM delivery_job WHERE game_id=$1 AND kind='REMINDER'`, id)
	f.call("PUT", path+"/booking", `{"expectedVersion":2,"status":"CONFIRMED","confirmedSeats":null}`, 200)
	reg := path + "/registrations"
	join := func(user int) string {
		result := f.request(user, "PUT", reg+"/me", "", uuid.NewString(), 200)
		var r roster.RosterResult
		if err := json.Unmarshal([]byte(result), &r); err != nil {
			t.Fatal(err)
		}
		return r.Registration.ID
	}
	join(3)
	leaving := join(7)
	f.call("POST", reg, `{"guestName":"Саша <лёд>","invitedBy":"00000000-0000-4000-8000-000000000021"}`, 200)
	join(8)
	join(10)
	f.call("PATCH", path, `{"expectedVersion":3,"confirmedStartsAt":"2032-01-07T14:00:00Z",
  "fields":{"startsAt":"2032-01-08T15:00:00Z","venue":"Зал","address":"Улица, 2"}}`, 200)
	f.call("PATCH", path, `{"expectedVersion":4,"confirmedStartsAt":"2032-01-08T15:00:00Z",
  "fields":{"price":{"unit":"PER_TEAM","amountKopecks":210050,"extra":null,"sourceText":null}}}`, 200)
	// A settings-only edit must not lose the outstanding change message.
	f.call("PATCH", path, `{"expectedVersion":5,"confirmedStartsAt":"2032-01-08T15:00:00Z",
  "fields":{"reminders":{"localTime":"12:30","twoHoursBefore":false,"dayBefore":false}}}`, 200)
	notice := f.tick("2032-01-05T00:01:00Z", 1)
	expectText(t, notice, "-1000000000001", "07.01.2032 19:00 → 08.01.2032 20:00", "Бар → Зал", "Улица, 1 → Улица, 2",
		"2100,50 ₽ за команду", "Саша &lt;лёд&gt; · легионер", "Резерв:", "id=5000000010",
		`<a href="https://t.me/quiz_bot/demo?startapp=north">Открыть расписание</a>`)
	f.request(7, "POST", path+"/reminders", "", uuid.NewString(), 403)
	f.call("POST", path+"/reminders", `{"chat":42}`, 422)
	key := uuid.NewString()
	manual := func() string { return f.request(3, "POST", path+"/reminders", "", key, 202) }
	first := manual()
	expectText(t, first, "acceptedAt")
	expectText(t, f.tick("2032-01-05T00:02:00Z", 1), "Бронь подтверждена", "id=5000000007")
	if manual() != first {
		t.Fatal("manual command did not replay")
	}
	// Simulate a stale job returned to the queue after the move.
	f.exec(`UPDATE delivery_job SET status='PENDING' WHERE kind='REMINDER' AND game_id=$1 AND payload->>'timingVersion'='1'`, id)
	f.tick("2032-01-07T07:00:00Z", 0)
	f.tick("2032-01-08T07:29:00Z", 0)
	f.request(7, "DELETE", reg+"/me?registrationId="+leaving+"&expectedStatus=MAIN&expectedWarnBeforeLeave=true", "", uuid.NewString(), 200)
	expectText(t, f.tick("2032-01-08T07:29:30Z", 1), "id=5000000008", "освободилось место")
	f.exec(`UPDATE delivery_job SET status='LEASED',lease_until=now()-interval '1 minute',attempts=1
  WHERE game_id=$1 AND kind='REMINDER' AND status='PENDING'`, id)
	text := f.tick("2032-01-08T07:30:00Z", 1)
	expectText(t, text, "Кино &lt;&amp;&gt;", "20:00", "id=5000000003", "id=5000000008", "Саша &lt;лёд&gt; · легионер", "Свободных мест: 0", "2100,50 ₽", "Улица, 2")
	if strings.Contains(text, "id=5000000007") || strings.Contains(text, "id=5000000010") || strings.Count(text, "tg://user") != 2 {
		t.Fatal(text)
	}
	f.call("POST", path+"/reminders", "", 202)
	cancelKey := uuid.NewString()
	for range 2 {
		f.request(3, "POST", path+"/cancel", `{"expectedVersion":6,"reason":"Ремонт <зала>"}`, cancelKey, 200)
	}
	f.exec(`UPDATE team_member SET active=false,display_name='Новое имя' WHERE team_id=$1 AND display_name='Петя'`, testutil.North)
	cancelled := f.tick("2032-01-08T07:31:00Z", 1)
	expectText(t, cancelled, "Игра отменена", "Дима", "Петя", "Саша &lt;лёд&gt; · легионер", "Ремонт &lt;зала&gt;", "Резерв:", "id=5000000010")
	f.call("POST", path+"/reminders", "", 409)
	f.tick("2032-01-09T01:00:00Z", 0)
}

func TestReminderClockDeadline(t *testing.T) {
	f := newReminderClock(t)
	path := f.publish("2032-01-07T14:00:00Z", `,"bookingDeadlineAt":"2032-01-07T05:00:00Z"`)
	f.call("PUT", path+"/registrations/me", "", 200)
	expectText(t, f.tick("2032-01-06T14:00:00Z", 1), "Проверь бронь", "В составе 1 при минимуме 4")
	f.clock = f.clock.Add(13 * time.Hour)
	if err := f.games.ProcessBookingChecks(t.Context()); err != nil {
		t.Fatal(err)
	}
	expectText(t, f.call("GET", "/tasks", "", 200), "BOOKING_DEADLINE", `"urgent":true`, "2032-01-07T05:00:00Z")
	var captain string
	if err := f.pool.QueryRow(t.Context(), "SELECT id FROM team_member WHERE team_id=$1 AND display_name='Юля'", testutil.North).Scan(&captain); err != nil {
		t.Fatal(err)
	}
	f.call("PATCH", path, `{"expectedVersion":2,"confirmedStartsAt":"2032-01-07T14:00:00Z","fields":{"captainId":"`+captain+`"}}`, 200)
	f.exec("UPDATE app_user SET can_dm=true WHERE telegram_user_id=5000000007")
	f.rejectDM = true
	expectText(t, f.tick("2032-01-07T03:00:01Z", 2), "5000000007 ", "-1000000000001", "tg://user?id=5000000007", "Заявка не подана")
	expectText(t, f.tick("2032-01-07T05:00:00Z", 1), "Срок подачи заявки наступил", "В составе 1")
	f.check(`SELECT count(*)=1 FROM delivery_job WHERE kind='REFRESH_PIN' AND status='PENDING' AND payload->>'reason'='deadline'`)
	f.check(`SELECT count(*)=1 FROM captain_task WHERE kind='BOOKING_DEADLINE' AND status='OPEN'`)
	f.check(`SELECT status='PUBLISHED' AND booking_status='NOT_REQUESTED' FROM game`)
	f.call("PUT", path+"/booking", `{"expectedVersion":3,"status":"DECLINED","confirmedSeats":null}`, 200)
	f.call("POST", path+"/reminders", "", 409)
	f.check(`SELECT count(*)=0 FROM captain_task WHERE kind='BOOKING_DEADLINE' AND status='OPEN'`)
	expectText(t, f.tick("2032-01-07T07:00:00Z", 1), "Площадка отказала в брони", "запись приостановлена")
}

func TestReminderClockMissedSlots(t *testing.T) {
	f := newReminderClock(t)
	f.publish("2032-01-05T05:30:00Z", "")
	f.tick("2032-01-05T08:00:00Z", 0)
	f.publish("2032-01-05T15:00:00Z", "")
	f.check("SELECT count(*)=0 FROM delivery_job WHERE kind='REMINDER'")
	path := f.publish("2032-01-06T09:00:00Z", `,"reminders":{"localTime":"12:00","dayBefore":true,"twoHoursBefore":true}`)
	f.call("PUT", path+"/registrations/me", "", 200)
	f.check("SELECT count(*)=2 FROM delivery_job WHERE kind='REMINDER'")
	expectText(t, f.tick("2032-01-06T07:05:00Z", 2), "Ждём подтверждение", "Проверь бронь")
	f.call("POST", path+"/reminders", "", 202)
	f.tick("2032-01-06T09:00:00Z", 0)
}

func TestReminderClockLocalDateAndRecovery(t *testing.T) {
	f := newReminderClock(t)
	// 20:30 UTC is already the following day in Yekaterinburg.
	path := f.publish("2032-01-06T20:30:00Z", `,"minToBook":2,"capacity":3,
		"showPrice":false,"showAddress":false,
		"reminders":{"localTime":"00:10","dayBefore":false,"twoHoursBefore":false}`)
	f.check(`SELECT run_at='2032-01-06 19:10Z' FROM delivery_job WHERE kind='REMINDER'`)
	f.call("PUT", path+"/registrations/me", "", 200)
	var joined roster.RosterResult
	r := f.request(7, "PUT", path+"/registrations/me", "", uuid.NewString(), 200)
	if err := json.Unmarshal([]byte(r), &joined); err != nil {
		t.Fatal(err)
	}
	f.call("PUT", path+"/booking", `{"expectedVersion":2,"status":"CONFIRMED","confirmedSeats":null}`, 200)
	f.tick("2032-01-06T19:09:00Z", 0)
	f.request(7, "DELETE", path+"/registrations/me?registrationId="+joined.Registration.ID+"&expectedStatus=MAIN&expectedWarnBeforeLeave=true", "", uuid.NewString(), 200)
	expectText(t, f.tick("2032-01-06T19:09:01Z", 1), "в составе 1 при минимуме 2", "Проверь число мест")
	// A persisted legacy slot has no scheduledAt. An interrupted, possibly
	// successful manual send must not be repeated during recovery.
	f.exec(`UPDATE delivery_job SET payload=payload-'scheduledAt' WHERE kind='REMINDER'`)
	f.call("POST", path+"/reminders", "", 202)
	f.exec(`UPDATE delivery_job SET attempts=1,status='SENDING',lease_until=now()-interval '1 minute'
		WHERE kind='REMINDER' AND payload->>'ruleId' LIKE 'manual:%'`)
	text := f.tick("2032-01-06T19:10:00Z", 1)
	expectText(t, text, "07.01.2032 01:30", "Бронь подтверждена", "Свободных мест: 2")
	if strings.Contains(text, "Улица") || strings.Contains(text, "Уточняется") {
		t.Fatal(text)
	}
	f.check(`SELECT count(*)=1 FROM delivery_job WHERE kind='REMINDER' AND status='UNKNOWN'`)
	f.clock = f.clock.Add(6 * time.Hour)
	if err := f.games.ProcessLifecycle(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.check(`SELECT status='FINISHED' AND roster_snapshot IS NOT NULL FROM game`)
	f.tick("2032-01-13T19:10:00Z", 0)
}
