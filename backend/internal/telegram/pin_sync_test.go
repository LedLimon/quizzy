package telegram_test

import (
	"context"
	"encoding/json"
	"fmt"
	"image/jpeg"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/LedLimon/quizzy/backend/internal/app"
	"github.com/LedLimon/quizzy/backend/internal/config"
	"github.com/LedLimon/quizzy/backend/internal/delivery"
	"github.com/LedLimon/quizzy/backend/internal/games"
	"github.com/LedLimon/quizzy/backend/internal/identity"
	"github.com/LedLimon/quizzy/backend/internal/roster"
	"github.com/LedLimon/quizzy/backend/internal/storage"
	"github.com/LedLimon/quizzy/backend/internal/teams"
	"github.com/LedLimon/quizzy/backend/internal/telegram"
	"github.com/LedLimon/quizzy/backend/internal/testutil"
)

type botAPI func(*http.Request) string

func (api botAPI) RoundTrip(r *http.Request) (*http.Response, error) {
	body := api(r)
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func success(result string) string { return `{"ok":true,"result":` + result + `}` }

func message(chat, id string) string {
	return success(fmt.Sprintf(`{"message_id":%s,"chat":{"id":%s},"from":{"id":42,"is_bot":true}}`, id, chat))
}

func rejected(code int, description string) string {
	return fmt.Sprintf(`{"ok":false,"error_code":%d,"description":%q,"parameters":{"retry_after":60}}`, code, description)
}

func TestPinPhotoDelivery(t *testing.T) {
	schedule := telegram.PinSchedule{PeriodStart: time.Now(), MyGamesURL: "https://t.me/quiz_bot/demo?startapp=north"}
	schedule.Games = []telegram.PinGame{{
		ID: "one", Title: "Классика", Organizer: "60 секунд", StartsAt: schedule.PeriodStart.Add(time.Hour),
		Status: "Пора бронировать", Capacity: 6, CanJoin: true, CanLeave: true,
	}}
	for _, edit := range []bool{false, true} {
		t.Run(fmt.Sprint("edit=", edit), func(t *testing.T) {
			count := 0
			api := botAPI(func(r *http.Request) string {
				count++
				defer r.Body.Close()
				rich := r.PostFormValue("rich_message")
				if edit != (r.URL.Path == "/bottest/editMessageText" && r.PostFormValue("message_id") == "11") ||
					!strings.Contains(rich, "Классика") || !strings.Contains(rich, "j:one") || !strings.Contains(rich, "l:one") {
					t.Fatalf("wrong post: %s %s", r.URL.Path, rich)
				}
				if count == 1 {
					file, _, err := r.FormFile("club60_0")
					if err != nil || !strings.Contains(rich, `"photo":{"type":"photo","media":"attach://club60_0"}`) {
						t.Fatalf("missing JPEG attachment: %v %s", err, rich)
					}
					defer file.Close()
					if _, err := jpeg.Decode(file); err != nil {
						t.Fatal(err)
					}
					return rejected(400, "Bad Request: not enough rights to send photos to the chat")
				}
				if strings.Contains(rich, "attach://") || r.MultipartForm != nil || !strings.Contains(rich, "60 секунд · Классика") {
					t.Fatal("fallback must keep the text and actions without photos")
				}
				return message("-1", "11")
			})
			syncer := telegram.PinSync{
				Client: telegram.Client{BotID: 42, Membership: telegram.Membership{Token: "test", Transport: api}},
				Render: func(context.Context, string, *string) (telegram.PinPayload, error) {
					return telegram.Render(schedule, telegram.PinRich)
				},
			}
			job := delivery.Job{Kind: "REFRESH_PIN", ChatID: -1, Payload: []byte("{}")}
			if edit {
				job.PinMessageID = 11
			}
			req, err := syncer.Prepare(t.Context(), job)
			if err != nil {
				t.Fatal(err)
			}
			if id, err := req.Send(t.Context()); err != nil || id != 11 || count != 2 {
				t.Fatalf("photo fallback: id=%d calls=%d err=%v", id, count, err)
			}
			job.PinMessageID, job.PinHash = 11, req.PinHash
			req, err = syncer.Prepare(t.Context(), job)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := req.Send(t.Context()); err != nil || count != 2 {
				t.Fatal("unchanged post was resent")
			}
		})
	}
}

func pinDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool, err := storage.Open(t.Context(), testutil.Postgres(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := storage.Migrate(t.Context(), pool); err != nil {
		t.Fatal(err)
	}
	return pool
}

func TestPinSyncWebhook(t *testing.T) {
	pool := pinDB(t)
	testutil.SetupInviter(t, pool, 1, -1, -2)
	cfg := config.Config{ExternalDeliveryEnabled: true, TelegramBotUsername: "quiz_bot", TelegramBotToken: testutil.BotToken,
		TelegramUpdateMode: "webhook", TelegramWebhookSecret: "secret", DefaultTimeZone: time.UTC, PinFormat: "rich", MiniAppShortName: "demo"}
	old := http.DefaultTransport
	defer func() { http.DefaultTransport = old }()
	var mu sync.Mutex
	links, sends := map[string]int{}, map[string]int{}
	var edits int
	http.DefaultTransport = botAPI(func(r *http.Request) string {
		mu.Lock()
		defer mu.Unlock()
		method := strings.TrimPrefix(r.URL.Path, "/bot"+testutil.BotToken+"/")
		chat := r.PostFormValue("chat_id")
		switch method {
		case "getMe":
			return success(`{"id":42,"is_bot":true,"username":"quiz_bot"}`)
		case "setWebhook":
			return success("true")
		case "getChat":
			return success(fmt.Sprintf(`{"id":%s,"type":"group","title":"Test","pinned_message":{"message_id":7}}`, chat))
		case "getChatMember":
			if r.PostFormValue("user_id") == "42" {
				return success(`{"user":{"id":42,"is_bot":true},"status":"administrator","can_pin_messages":false}`)
			}
			return success(`{"user":{"id":1,"first_name":"Ada"},"status":"administrator"}`)
		case "sendMessage":
			links[chat]++
			if !strings.Contains(r.PostFormValue("reply_markup"), "https://t.me/quiz_bot/demo?startapp=") {
				t.Error("missing setup link")
			}
			return message(chat, fmt.Sprint(links[chat]))
		case "sendRichMessage":
			sends[chat]++
			payload := r.PostFormValue("rich_message")
			if !strings.Contains(payload, "Мои игры") || !strings.Contains(payload, "https://t.me/quiz_bot/demo?startapp=") {
				t.Errorf("missing link: %s", payload)
			}
			if !strings.Contains(payload, "Онлайн") {
				t.Error("sent an empty schedule")
			}
			return message(chat, fmt.Sprint(40+sends[chat]))
		case "editMessageText":
			edits++
			if chat != "-1" || r.PostFormValue("message_id") != "41" || !strings.Contains(r.PostFormValue("rich_message"), "Онлайн") {
				t.Error("edited wrong message or missing published game")
			}
			if edits == 1 {
				return message(chat, "41")
			}
			return rejected(400, "Bad Request: message to edit not found")
		}
		t.Errorf("unexpected Bot API method %s", method)
		return ""
	})
	mux := app.New(pool, cfg, time.Now)
	stop, err := app.StartTelegram(t.Context(), mux, pool, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	for i, chat := range []int{-1, -2, -1, -2} {
		body := fmt.Sprintf(`{"update_id":%d,"message":{"chat":{"id":%d,"type":"group"},"from":{"id":1},"text":"/setup"}}`, i+1, chat)
		req := httptest.NewRequest("POST", "https://example.org/telegram/webhook", strings.NewReader(body))
		req.Header.Set("X-Telegram-Bot-Api-Secret-Token", "secret")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Code != 200 {
			t.Fatal(w.Code)
		}
	}
	wait := func(count int) {
		t.Helper()
		var done, sent int
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
			err := pool.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM telegram_setup_hint WHERE status='SENT'),
				count(*) FROM delivery_job WHERE kind='REFRESH_PIN' AND status='SENT'`).Scan(&done, &sent)
			if err != nil {
				t.Fatal(err)
			}
			if done == 4 && sent == count {
				return
			}
		}
		t.Fatalf("%d setup replies, %d posts delivered, want %d", done, sent, count)
	}
	wait(0)
	var team, key string
	if err := pool.QueryRow(t.Context(), "SELECT id,public_key FROM team WHERE chat_id=-1").Scan(&team, &key); err != nil {
		t.Fatal(err)
	}
	var cookie *http.Cookie
	var login struct {
		CSRF string `json:"csrfToken"`
	}
	call := func(method, path, body string, want int, out any) {
		t.Helper()
		r := httptest.NewRequest(method, "https://example.org/api/v1/"+path, strings.NewReader(body))
		r.Header.Set("Idempotency-Key", uuid.NewString())
		r.Header.Set("Content-Type", "application/json")
		if cookie != nil {
			r.AddCookie(cookie)
			r.Header.Set("X-CSRF-Token", login.CSRF)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != want || out != nil && json.Unmarshal(w.Body.Bytes(), out) != nil {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body)
		}
		if cookie == nil {
			cookie = w.Result().Cookies()[0]
		}
	}
	launch := testutil.SignedLaunch(`{"id":1,"first_name":"Ada"}`, key, time.Now())
	call("POST", "auth/telegram", fmt.Sprintf(`{"initData":%q}`, launch), 200, &login)
	base := "teams/" + team
	var draft games.Detail
	call("POST", base+"/games", fmt.Sprintf(`{"fields":{"title":"Онлайн","startsAt":%q,
		"format":"ONLINE","instructions":"Встреча в чате"},"joinCreator":false}`,
		time.Now().UTC().Truncate(time.Hour).Add(24*time.Hour).Format(time.RFC3339)), 201, &draft)
	drafts := `{"drafts":[{"gameId":"` + draft.Game.ID + `","expectedVersion":1}]`
	var preview games.Preview
	call("POST", base+"/schedule/preview", drafts+"}", 200, &preview)
	var publication games.Publication
	call("POST", base+"/schedule/publish", drafts+`,"expectedPreviewVersion":"`+preview.PreviewVersion+`"}`, 200, &publication)
	wait(1)
	repair := base + "/publications/" + publication.ID + "/repair"
	call("POST", repair, "", 202, nil)
	wait(2)
	call("POST", repair, "", 202, nil)
	wait(3)
	var settings teams.Settings
	call("GET", base+"/settings", "", 200, &settings)
	p := settings.Pin
	if p.Status != "DELIVERED" || p.RenderedRevision == nil || *p.RenderedRevision != 1 || !p.CanPin || p.LastSuccessAt == nil {
		t.Fatalf("settings: %+v", p)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(links) != 1 || links["1"] != 4 || sends["-1"] != 2 || sends["-2"] != 0 ||
		edits != 2 {
		t.Fatalf("links: %v, created: %v, edits: %d", links, sends, edits)
	}
}

func legacyGame(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	_, err := pool.Exec(t.Context(), `INSERT INTO game(team_id,title,starts_at,time_zone,details,min_to_book,capacity,waitlist_enabled,reminders,status)
		VALUES ($1,'Квиз',now()+interval '2 days','Europe/Moscow','{}',2,2,true,'{}','PUBLISHED')`, testutil.North)
	if err != nil {
		t.Fatal(err)
	}
}

func TestPinSyncRecovery(t *testing.T) {
	ctx := t.Context()
	pool := pinDB(t)
	testutil.TwoTeams(t, pool)
	exec := func(query string) {
		t.Helper()
		if _, err := pool.Exec(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	refresh := func() {
		t.Helper()
		if err := pinWorker(pool, nil).Refresh(ctx, ""); err != nil {
			t.Fatal(err)
		}
	}
	legacyGame(t, pool)
	// A restoration with a missing job. Only this chat has a revision.
	exec("UPDATE team SET schedule_revision=1 WHERE public_key='north'")
	// A crashed notification worker shares the same exclusive team lease.
	// Recover its lease but never claim the notification as a pin.
	exec(`INSERT INTO delivery_job(team_id,kind,dedupe_key,status,lease_until)
		SELECT id,'PROMOTED','other','LEASED',now()-interval '1 minute' FROM team WHERE public_key='north'`)
	refresh()
	refresh()
	const chat = "-1000000000001"
	step := func(expected ...string) {
		t.Helper()
		w := pinWorker(pool, func(r *http.Request) string {
			call := strings.TrimPrefix(r.URL.Path, "/bottest/") + ":" + r.PostFormValue("message_id")
			if r.PostFormValue("chat_id") != chat || len(expected) < 2 || call != expected[0] {
				t.Fatalf("unexpected %s in %s, expected %v", call, r.PostFormValue("chat_id"), expected)
			}
			result := expected[1]
			expected = expected[2:]
			return result
		})
		runPin(t, w, len(expected) > 0)
		if len(expected) != 0 {
			t.Fatalf("missing calls %v", expected)
		}
	}
	notModified := rejected(400, "Bad Request: message is not modified: specified new message content is exactly the same")
	step("sendMessage:", message(chat, "11"))
	exec("UPDATE game SET title='Обновлено'")
	exec("UPDATE team SET schedule_revision=2 WHERE public_key='north'")
	refresh()
	step("editMessageText:11", rejected(429, "limited"))
	// A restart must preserve the address and the chat-wide pause.
	refresh()
	step()
	exec("UPDATE delivery_attempt SET retry_at=now()-interval '1 minute' WHERE retry_at IS NOT NULL")
	exec("UPDATE delivery_job SET run_at=now() WHERE kind='REFRESH_PIN' AND status='PENDING'")
	step("editMessageText:11", rejected(403, "bot is not an administrator"))
	if p := pinState(t, pool); p.CanPin || p.Status != "FAILED" || p.LastSuccessAt == nil {
		t.Fatalf("access denial: %+v", p)
	}
	checkRepair := func(status string) {
		t.Helper()
		var count int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM captain_task
			WHERE team_id=$1 AND kind='PIN_REPAIR' AND status=$2 AND data->>'message' <> '' AND data->>'message' NOT LIKE '%закреп%'`,
			testutil.North, status).Scan(&count); err != nil || count != 1 {
			t.Fatalf("expected one %s repair task, got %d: %v", status, count, err)
		}
	}
	checkRepair("OPEN")
	refresh()
	step()
	exec("UPDATE team SET bot_can_deliver=true, bot_can_send=true, schedule_revision=3 WHERE public_key='north'")
	refresh()
	step("editMessageText:11", notModified)
	if p := pinState(t, pool); !p.CanPin || p.Status != "DELIVERED" || p.RenderedRevision == nil || *p.RenderedRevision != 3 {
		t.Fatalf("recovered: %+v", p)
	}
	checkRepair("DONE")

	// Simulate an ambiguous edit followed by a return to the last
	// confirmed content. The old hash must not suppress the corrective edit.
	exec("UPDATE team SET schedule_revision=4,public_key='changed' WHERE public_key='north'")
	refresh()
	step("editMessageText:11", "")
	exec("UPDATE team SET schedule_revision=5,public_key='north' WHERE public_key='changed'")
	refresh()
	step("editMessageText:11", message(chat, "11"))
	exec("UPDATE team SET schedule_revision=6,public_key='changed' WHERE public_key='north'")
	refresh()
	step("editMessageText:11", rejected(400, "Bad Request: message can't be edited"))
	refresh()
	step()
	if p := pinState(t, pool); p.Status != "FAILED" || p.RenderedRevision == nil || *p.RenderedRevision != 5 {
		t.Fatalf("not evidence of deletion: %+v", p)
	}

	exec("UPDATE team SET schedule_revision=7,public_key='north' WHERE public_key='changed'")
	refresh()
	step("editMessageText:11", rejected(400, "Bad Request: message to edit not found"))
	step("sendMessage:", "")
	p := pinState(t, pool)
	if p.Status != "UNKNOWN" || p.Review == nil {
		t.Fatalf("missing review: %+v", p)
	}
	exec("UPDATE team SET schedule_revision=8 WHERE public_key='north'")
	refresh()
	step()
	confirm := func(id int64) {
		t.Helper()
		p := pinState(t, pool)
		if p.Review == nil {
			t.Fatalf("expected review: %+v", p)
		}
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			r := delivery.Review{TeamID: testutil.North, JobID: p.Review.JobID, Attempt: p.Review.Attempt}
			return r.Confirm(ctx, tx, id)
		}); err != nil {
			t.Fatal(err)
		}
		refresh()
	}
	confirm(12)
	step("editMessageText:12", rejected(400, "Bad Request: message to edit not found"))
	step()
	confirm(13)
	step("editMessageText:13", notModified)
	step()
	if p := pinState(t, pool); p.Status != "DELIVERED" || p.RenderedRevision == nil || *p.RenderedRevision != 8 {
		t.Fatalf("confirmed: %+v", p)
	}

	// Crash after Telegram accepts the replacement but before committing
	// the result. A new worker must wait for review, never blindly resend.
	exec("UPDATE team SET schedule_revision=9, public_key='changed' WHERE public_key='north'")
	refresh()
	step("editMessageText:13", rejected(400, "Bad Request: message to edit not found"))
	crashed := pinWorker(pool, func(r *http.Request) string {
		if r.URL.Path != "/bottest/sendMessage" {
			t.Fatalf("unexpected %s", r.URL.Path)
		}
		exec("UPDATE delivery_job SET lease_until=now()-interval '1 minute' WHERE status='SENDING'")
		return message(chat, "14")
	})
	if worked, err := crashed.RunOnce(ctx); !worked || err == nil {
		t.Fatal("late result accepted after lease expiry")
	}
	step()
	confirm(14)
	step("editMessageText:14", notModified)
	step()
	// A move changes the target even when the schedule revision is stable.
	exec("UPDATE team SET chat_id=-300 WHERE public_key='changed'")
	refresh()
	runPin(t, pinWorker(pool, func(*http.Request) string {
		t.Fatal("delivery to a new chat without review")
		return ""
	}), true)
	if p := pinState(t, pool); p.Status != "UNKNOWN" || p.Review == nil || p.LastSuccessAt != nil {
		t.Fatalf("move credited the old pin: %+v", p)
	}
}

type members struct{}

func (members) IsMember(context.Context, int64, int64) (bool, error) { return true, nil }

func pinWorker(pool *pgxpool.Pool, api botAPI) delivery.Worker {
	s := games.Service{Pool: pool, Access: teams.Access{Now: time.Now}, PinFormat: telegram.PinText, MiniAppURL: "https://t.me/quiz_bot/demo"}
	client := telegram.Client{BotID: 42, Membership: telegram.Membership{Token: "test", Transport: api}}
	syncPins := telegram.PinSync{Client: client, Render: s.RenderPin}
	return delivery.Worker{Pool: pool, Kind: "REFRESH_PIN", Prepare: syncPins.Prepare}
}

func runPin(t *testing.T, w delivery.Worker, want bool) {
	t.Helper()
	if worked, err := w.RunOnce(t.Context()); err != nil || worked != want {
		t.Fatalf("RunOnce: worked=%v, want %v, err=%v, pin=%+v", worked, want, err, pinState(t, w.Pool))
	}
}

func pinState(t *testing.T, pool *pgxpool.Pool) delivery.Pin {
	t.Helper()
	var p delivery.Pin
	if err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
		var err error
		p, _, err = delivery.ReadPin(t.Context(), tx, testutil.North)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestPinSyncRoster(t *testing.T) {
	ctx := t.Context()
	pool := pinDB(t)
	testutil.TwoTeams(t, pool)
	var gameID string
	err := pool.QueryRow(ctx, `INSERT INTO game(team_id,title,starts_at,time_zone,details,min_to_book,capacity,waitlist_enabled,reminders,status)
        VALUES ($1,'Квиз & сон',now()+interval '2 days','Europe/Moscow','{}',2,2,true,'{}','PUBLISHED') RETURNING id`, testutil.North).Scan(&gameID)
	if err != nil {
		t.Fatal(err)
	}
	svc := roster.Service{DB: pool, Access: teams.Access{Pool: pool, Members: members{}, Now: time.Now}}
	command := func(n int) roster.Command {
		return roster.Command{TeamID: testutil.North, GameID: gameID, Key: uuid.NewString(), Caller: roster.Callback(fmt.Sprintf("00000000-0000-4000-8000-%012d", n))}
	}
	join := func(n int) string {
		t.Helper()
		r, err := svc.Join(ctx, roster.JoinCommand{Command: command(n)})
		if err != nil {
			t.Fatal(err)
		}
		return r.Registration.ID
	}
	leave := func(n int, id string) {
		t.Helper()
		if _, err := svc.Leave(ctx, roster.LeaveCommand{Command: command(n), RegistrationID: id}); err != nil {
			t.Fatal(err)
		}
	}
	dima := join(3)
	var edits, sends int
	var api botAPI
	api = func(r *http.Request) string {
		chat := r.PostFormValue("chat_id")
		if chat != "-1000000000001" {
			t.Fatal("wrong team")
		}
		text := r.PostFormValue("text")
		buttons := r.PostFormValue("reply_markup")
		id := strings.ReplaceAll(gameID, "-", "")
		if !strings.Contains(buttons, "j:"+id) || !strings.Contains(buttons, "l:"+id) ||
			!strings.Contains(buttons, "?startapp=north") || !strings.Contains(text, "Квиз &amp; сон") {
			t.Fatalf("payload: %q %q", text, buttons)
		}
		switch r.URL.Path {
		case "/bottest/sendMessage":
			sends++
			if !strings.Contains(text, "1/2 · Дима") {
				t.Fatal(text)
			}
		case "/bottest/editMessageText":
			if r.PostFormValue("message_id") != "11" {
				t.Fatal("wrong edit")
			}
			edits++
			switch edits {
			case 1:
				if !strings.Contains(text, "2/2 · Дима, Юля") || !strings.Contains(text, "Резерв · 1 · Петя") {
					t.Fatal(text)
				}
				// Hold the response while the player leaves and another
				// worker tries to send the new revision.
				leave(3, dima)
				runPin(t, pinWorker(pool, api), false)
			case 2:
				if !strings.Contains(text, "2/2 · Юля, Петя") || strings.Contains(text, "Дима") {
					t.Fatal(text)
				}
			default:
				t.Fatal("redundant edit")
			}
		default:
			t.Fatalf("unexpected method %s", r.URL.Path)
		}
		return message(chat, "11")
	}
	runPin(t, pinWorker(pool, api), true)
	join(7)
	join(8)
	runPin(t, pinWorker(pool, api), true)
	if p := pinState(t, pool); p.Status != "PENDING" || p.RenderedRevision == nil || *p.RenderedRevision != 3 || p.ScheduleRevision != 4 {
		t.Fatalf("lost change: %+v", p)
	}
	runPin(t, pinWorker(pool, api), true)
	// An entire burst that leaves the rendered content unchanged must
	// advance the revision without an API call.
	leave(10, join(10))
	runPin(t, pinWorker(pool, api), true)
	runPin(t, pinWorker(pool, api), false)
	if p := pinState(t, pool); p.Status != "DELIVERED" || p.RenderedRevision == nil || *p.RenderedRevision != 6 || sends != 1 || edits != 2 {
		t.Fatalf("final post: %+v, sends=%d edits=%d", p, sends, edits)
	}
}

func TestPinSyncRepairConcurrency(t *testing.T) {
	for _, when := range []string{"before_change", "after_change", "during_edit", "repair_during_edit", "rights_restored"} {
		t.Run(when, func(t *testing.T) {
			ctx := t.Context()
			db := pinDB(t)
			testutil.TwoTeams(t, db)
			legacyGame(t, db)
			ch := "-1000000000001"
			access := teams.Access{Pool: db, Members: members{}, Now: time.Now}
			sessions := identity.Sessions{Pool: db, Teams: access, Now: time.Now, BotToken: testutil.BotToken}
			session, err := sessions.Login(ctx, testutil.SignedLaunch("{\"id\":5000000003,\"first_name\":\"Dima\"}", "", time.Now()), uuid.NewString(), "/api/v1/auth/telegram")
			if err != nil {
				t.Fatal(err)
			}
			actor, err := sessions.Authenticate(ctx, session.Token)
			if err != nil {
				t.Fatal(err)
			}
			svc := games.Service{Pool: db, Access: access}
			repair := func() {
				p, err := svc.RepairPin(ctx, testutil.North, actor, games.Command{Target: "/pin/repair", Key: uuid.NewString()})
				if err != nil {
					t.Fatal(err)
				}
				if p.Status != "PENDING" {
					t.Fatalf("repair not accepted: %+v", p)
				}
			}
			exec := func(q string) {
				if _, err := db.Exec(ctx, q); err != nil {
					t.Fatal(err)
				}
			}
			exec("UPDATE team SET schedule_revision=1 WHERE public_key='north'")
			change := func() {
				err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
					if _, err := tx.Exec(ctx, "UPDATE team SET schedule_revision=2 WHERE public_key='north'"); err != nil {
						return err
					}
					return (delivery.Queue{}).Enqueue(ctx, tx, delivery.Job{TeamID: testutil.North, Kind: "REFRESH_PIN", DedupeKey: "test", Payload: []byte("{\"revision\":2,\"reason\":\"edit\"}")})
				})
				if err != nil {
					t.Fatal(err)
				}
			}
			deleted := false
			editCount := 0
			sendCount := 0
			worker := pinWorker(db, func(r *http.Request) string {
				switch r.URL.Path {
				case "/bottest/sendMessage":
					sendCount++
					deleted = false
					if sendCount == 1 {
						return message(ch, "11")
					}
					return message(ch, "12")
				case "/bottest/editMessageText":
					editCount++
					if editCount == 1 {
						switch when {
						case "during_edit":
							change()
						case "repair_during_edit":
							repair()
						}
					}
					if deleted {
						return rejected(400, "Bad Request: message to edit not found")
					}
					return rejected(400, "Bad Request: message is not modified")
				}
				t.Fatal("unexpected message")
				return ""
			})
			if err := worker.Refresh(ctx, ""); err != nil {
				t.Fatal(err)
			}
			runPin(t, worker, true)
			// Even an identical render must not suppress a requested repair.
			wantSends := 1
			switch when {
			case "before_change", "after_change":
				wantSends++
				deleted = true
				if when == "before_change" {
					repair()
					change()
				} else {
					change()
					repair()
				}
			case "rights_restored":
				deleted = true
				wantSends++
				for i, allowed := range []bool{false, true, false, true} {
					err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
						return teams.BotPermissions(ctx, tx, -1000000000001, time.Now().Unix()+int64(i+1), int64(i+1), allowed, allowed)
					})
					if err != nil {
						t.Fatal(err)
					}
					if p := pinState(t, db); p.CanPin != allowed || p.Status != "FAILED" {
						t.Fatalf("previous delivery hid a lost pin: %+v", p)
					}
				}
				repair()
			case "during_edit":
				repair()
			case "repair_during_edit":
				// Force a normal edit, then request repair inside its HTTP call.
				exec("UPDATE team SET public_key='changed', schedule_revision=2 WHERE public_key='north'")
				if err := worker.Refresh(ctx, ""); err != nil {
					t.Fatal(err)
				}
			}
			for i := 0; i < 5; i++ {
				did, err := worker.RunOnce(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if !did {
					break
				}
			}
			var repaired bool
			if err := db.QueryRow(ctx, "SELECT pin_repair_id IS NULL FROM team WHERE id=$1", testutil.North).Scan(&repaired); err != nil || !repaired {
				t.Fatalf("repair request still outstanding: %v", err)
			}
			if when == "rights_restored" {
				var closed bool
				err := db.QueryRow(ctx, `SELECT count(*)=1 AND bool_and(status='DONE') FROM captain_task
					WHERE team_id=$1 AND kind='PIN_REPAIR'`, testutil.North).Scan(&closed)
				if err != nil || !closed {
					t.Fatalf("expected a single resolved repair task: %v", err)
				}
			}
			if editCount == 0 || sendCount != wantSends || pinState(t, db).Status != "DELIVERED" {
				t.Fatalf("status=%s, deleted=%v, edits=%d, sends=%d", pinState(t, db).Status, deleted, editCount, sendCount)
			}
		})
	}
}
