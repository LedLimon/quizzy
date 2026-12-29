package api_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/LedLimon/quizzy/backend/internal/api"
	"github.com/LedLimon/quizzy/backend/internal/games"
	"github.com/LedLimon/quizzy/backend/internal/identity"
	"github.com/LedLimon/quizzy/backend/internal/roster"
	"github.com/LedLimon/quizzy/backend/internal/teams"
	"github.com/LedLimon/quizzy/backend/internal/telegram"
	"github.com/LedLimon/quizzy/backend/internal/testutil"
)

type brokenConnection struct {
	http.ResponseWriter
	attempted *string
}

func (w brokenConnection) Write(data []byte) (int, error) {
	*w.attempted = string(data)
	return 0, io.ErrClosedPipe
}

func TestRegistrationAPI(t *testing.T) {
	pool, game := testutil.RegistrationGame(t)
	clock := time.Now().UTC().Truncate(time.Second)
	now := func() time.Time { return clock }
	adapter := &membership{}
	access := teams.Access{Pool: pool, Now: now, Members: adapter}
	sessions := identity.Sessions{Pool: pool, Now: now, Teams: access, BotToken: testToken}
	mux := http.NewServeMux()
	api.RegisterAuth(mux, sessions)
	api.RegisterGames(mux, sessions, games.Service{Pool: pool, Access: access})
	anon := client{Handler: mux}
	c := anon.login(t, uuid.NewString(), signed(dima, "north", clock), clock.Add(time.Hour))
	path := "/api/v1/teams/" + testutil.North + "/games/" + game + "/registrations/me"
	result := func(w *httptest.ResponseRecorder, status string) roster.RosterResult {
		t.Helper()
		var res roster.RosterResult
		if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" ||
			json.Unmarshal(w.Body.Bytes(), &res) != nil || res.Registration == nil || res.Registration.Status != status ||
			res.Registration.ID == "" || res.GameID != game || res.TeamID != testutil.North || res.Message == "" {
			t.Fatalf("want %s, got %d %s", status, w.Code, w.Body)
		}
		return res
	}
	checkError(t, gameCall(anon, "PUT", path, uuid.NewString(), ""), 401, "SESSION_EXPIRED")
	noCSRF := c
	noCSRF.csrf = ""
	checkError(t, gameCall(noCSRF, "PUT", path, uuid.NewString(), ""), 403, "INVALID_CSRF")
	for _, k := range []string{"", "bad"} {
		checkError(t, gameCall(c, "PUT", path, k, ""), 422, "VALIDATION_ERROR")
	}
	checkError(t, gameCall(c, "PUT", path, uuid.NewString(), `{"userId":1}`), 422, "VALIDATION_ERROR")
	foreign := strings.Replace(path, testutil.North, testutil.Bridges, 1)
	checkError(t, gameCall(c, "PUT", foreign, uuid.NewString(), ""), 404, "NOT_FOUND")

	key := uuid.NewString()
	joined := gameCall(c, "PUT", path, key, "")
	first := result(joined, "MAIN")
	if first.Roster.MainCount != 1 || first.RosterVersion != 1 || first.Registration.Position != nil {
		t.Fatalf("join: %+v", first)
	}
	checkError(t, gameCall(c, "PUT", path+"?changed=true", key, ""), 409, "IDEMPOTENCY_CONFLICT")
	leave := path + "?registrationId=" + first.Registration.ID + "&expectedStatus=MAIN&expectedWarnBeforeLeave=false"
	for _, bad := range []string{path, leave + "&expectedStatus=MAIN", strings.Replace(leave, "false", "0", 1),
		strings.Replace(leave, "MAIN", "LEFT", 1), strings.Replace(leave, first.Registration.ID, "bad", 1)} {
		checkError(t, gameCall(c, "DELETE", bad, uuid.NewString(), ""), 422, "VALIDATION_ERROR")
	}
	checkError(t, gameCall(c, "DELETE", strings.Replace(leave, first.Registration.ID, uuid.NewString(), 1), uuid.NewString(), ""), 404, "NOT_FOUND")
	badKey := uuid.NewString()
	checkError(t, gameCall(c, "DELETE", strings.Replace(leave, "MAIN", "WAITLIST", 1), badKey, ""), 409, "STALE_REGISTRATION")
	checkError(t, gameCall(c, "DELETE", leave, badKey, ""), 409, "IDEMPOTENCY_CONFLICT")
	checkError(t, gameCall(c, "DELETE", strings.Replace(leave, "false", "true", 1), uuid.NewString(), ""), 409, "STALE_REGISTRATION")

	leaveKey := uuid.NewString()
	disconnected := c
	var attempted string
	disconnected.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mux.ServeHTTP(brokenConnection{w, &attempted}, r)
	})
	if lost := gameCall(disconnected, "DELETE", leave, leaveKey, ""); lost.Code != 200 || lost.Body.Len() != 0 || attempted == "" {
		t.Fatal("expected a lost DELETE response")
	}
	if replay := gameCall(c, "PUT", path, key, ""); replay.Body.String() != joined.Body.String() {
		t.Fatal("lost PUT response not replayed")
	}
	newJoin := result(gameCall(c, "PUT", path, uuid.NewString(), ""), "MAIN")
	if newJoin.Registration.ID == first.Registration.ID || newJoin.RosterVersion != 3 {
		t.Fatal("unexpected replacement registration")
	}
	replay := gameCall(c, "DELETE", leave, leaveKey, "")
	if res := result(replay, "LEFT"); replay.Body.String() != attempted || res.Roster.MainCount != 0 || res.Registration.ID != first.Registration.ID {
		t.Fatalf("lost DELETE response not replayed: %+v", res)
	}
	checkError(t, gameCall(c, "DELETE", leave, uuid.NewString(), ""), 409, "STALE_REGISTRATION")
	checkError(t, gameCall(c, "DELETE", strings.Replace(leave, first.Registration.ID, newJoin.Registration.ID, 1), leaveKey, ""), 409, "IDEMPOTENCY_CONFLICT")
	if res := result(gameCall(c, "PUT", path, uuid.NewString(), ""), "MAIN"); res.Registration.ID != newJoin.Registration.ID || res.RosterVersion != 3 {
		t.Fatal("replay changed the current registration")
	}
	adapter.offline = true
	checkError(t, gameCall(c, "PUT", path, key, ""), 503, "MEMBERSHIP_UNAVAILABLE")
	adapter.offline = false
	leave = strings.Replace(leave, first.Registration.ID, newJoin.Registration.ID, 1)
	if _, err := pool.Exec(t.Context(), `UPDATE game SET booking_status='CONFIRMED',confirmed_seats=1 WHERE id=$1`, game); err != nil {
		t.Fatal(err)
	}
	checkError(t, gameCall(c, "DELETE", leave, uuid.NewString(), ""), 409, "STALE_REGISTRATION")
	result(gameCall(c, "DELETE", strings.Replace(leave, "false", "true", 1), uuid.NewString(), ""), "LEFT")
	if _, err := pool.Exec(t.Context(), `UPDATE game SET starts_at=now() WHERE id=$1`, game); err != nil {
		t.Fatal(err)
	}
	checkError(t, gameCall(c, "PUT", path, uuid.NewString(), ""), 409, "SIGNUP_CLOSED")
	clock = clock.Add(time.Hour)
	checkError(t, gameCall(c, "PUT", path, key, ""), 401, "SESSION_EXPIRED")
}

type botTransport func(*http.Request) (*http.Response, error)

func (f botTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestRegistrationAPILastSeatAgainstTelegram(t *testing.T) {
	testRegistrationRace(t, false)
}

func TestRegistrationAPIHeldSeatAgainstTelegram(t *testing.T) {
	testRegistrationRace(t, true)
}

func testRegistrationRace(t *testing.T, held bool) {
	ctx := t.Context()
	pool, game := testutil.RegistrationGame(t)
	clock := time.Now().UTC().Truncate(time.Second)
	now := func() time.Time { return clock }
	adapter := &membership{}
	access := teams.Access{Pool: pool, Now: now, Members: adapter}
	sessions := identity.Sessions{Pool: pool, Now: now, Teams: access, BotToken: testToken}
	mux := http.NewServeMux()
	api.RegisterAuth(mux, sessions)
	api.RegisterGames(mux, sessions, games.Service{Pool: pool, Access: access})
	c := client{Handler: mux}.login(t, uuid.NewString(), signed(dima, "north", clock), clock.Add(time.Hour))
	path := "/api/v1/teams/" + testutil.North + "/games/" + game + "/registrations/me"
	var offered string
	if held {
		api.RegisterManagement(mux, sessions)
		if _, err := pool.Exec(ctx, "UPDATE game SET starts_at=clock_timestamp()+interval '1 hour' WHERE id=$1", game); err != nil {
			t.Fatal(err)
		}
		manual := strings.TrimSuffix(path, "/me")
		main := request[roster.RosterResult](t, c, "POST", manual, `{"guestName":"Первый"}`)
		waiter := request[roster.RosterResult](t, c, "POST", manual, `{"guestName":"Второй"}`)
		offered = waiter.Registration.ID
		request[roster.RosterResult](t, c, "DELETE", manual+"/"+main.Registration.ID+"?reason=BY_REQUEST", "")
	}

	// Match the two membership checks before either transport can take the seat.
	httpReady, telegramReady := make(chan struct{}), make(chan struct{})
	wait := func(ready chan struct{}) {
		select {
		case <-ready:
		case <-time.After(5 * time.Second):
			t.Error("requests did not overlap")
		}
	}
	adapter.onCheck = func(int64) { close(httpReady); wait(telegramReady) }
	var answer string
	bot := telegram.Client{BotID: 8, Membership: telegram.Membership{Token: "test", Transport: botTransport(func(r *http.Request) (*http.Response, error) {
		result := "true"
		switch r.URL.Path {
		case "/bottest/getChatMember":
			if r.PostFormValue("chat_id") != "-1000000000001" || r.PostFormValue("user_id") != "5000000007" {
				t.Error("incorrect membership lookup")
			}
			close(telegramReady)
			wait(httpReady)
			result = `{"user":{"id":5000000007},"status":"member"}`
		case "/bottest/answerCallbackQuery":
			if r.PostFormValue("callback_query_id") != "last" {
				t.Error("wrong query ID")
			}
			answer = r.PostFormValue("text")
		default:
			t.Error("unexpected public message")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"ok":true,"result":` + result + `}`))}, nil
	})}}
	updates := telegram.Updates{Pool: pool, Client: bot}
	mux.HandleFunc("POST /telegram/webhook", updates.Webhook("secret"))
	body := `{"update_id":42,"callback_query":{"id":"last","from":{"id":5000000007},
		"message":{"message_id":42,"date":123,"from":{"is_bot":true,"id":8},"chat":{"id":-1000000000001,"type":"group"}},
		"data":"j:` + strings.ReplaceAll(game, "-", "") + `"}}`
	r := httptest.NewRequest("POST", "https://example.org/telegram/webhook", strings.NewReader(body))
	r.Header.Set("X-Telegram-Bot-Api-Secret-Token", "secret")
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatalf("webhook: %d", w.Code)
	}
	response := make(chan *httptest.ResponseRecorder, 1)
	go func() { response <- gameCall(c, "PUT", path, uuid.NewString(), "") }()
	worked, err := updates.ProcessOne(ctx)
	got := <-response
	adapter.onCheck = nil
	var res roster.RosterResult
	if !worked || err != nil || got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &res) != nil || res.Registration == nil {
		t.Fatalf("telegram: %v %v, HTTP: %d %s", worked, err, got.Code, got.Body)
	}
	if held {
		var ok bool
		err := pool.QueryRow(ctx, `
			SELECT count(*) FILTER (WHERE status='WAITLIST')=3 AND count(*) FILTER (WHERE status='MAIN')=0
				AND count(seat_offer_id)=1 AND bool_or(id=$2 AND seat_offer_id IS NOT NULL)
			FROM registration WHERE game_id=$1`, game, offered).Scan(&ok)
		if err != nil || !ok || res.Registration.Status != "WAITLIST" || !strings.Contains(answer, "резерве №") {
			t.Fatalf("held seat bypassed: HTTP %+v, Telegram %q, err=%v", res.Registration, answer, err)
		}
		return
	}
	var main, reserve, foreign string
	err = pool.QueryRow(ctx, `
		SELECT max(u.id::text) FILTER (WHERE r.status='MAIN' AND queue_seq=1),
		       max(u.id::text) FILTER (WHERE r.status='WAITLIST' AND queue_seq=2),
		       max(r.id::text) FILTER (WHERE u.telegram_user_id=5000000007)
		FROM registration r JOIN team_member m ON m.id=r.member_id JOIN app_user u ON u.id=m.user_id
		WHERE r.team_id=$1 AND r.game_id=$2 HAVING count(*)=2`, testutil.North, game).Scan(&main, &reserve, &foreign)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("HTTP %s, Telegram %q", res.Registration.Status, answer)
	if main == testutil.Dima {
		if res.Registration.Status != "MAIN" || !strings.Contains(answer, "резерве №1") {
			t.Fatal("incorrect winner or reserve position")
		}
	} else if reserve != testutil.Dima || res.Registration.Status != "WAITLIST" || res.Registration.Position == nil ||
		*res.Registration.Position != 1 || !strings.Contains(answer, "место 1 из 1") {
		t.Fatal("incorrect winner or reserve position")
	}
	leave := path + "?registrationId=" + foreign + "&expectedStatus=MAIN&expectedWarnBeforeLeave=false"
	checkError(t, gameCall(c, "DELETE", leave, uuid.NewString(), ""), 404, "NOT_FOUND")
	leave = path + "?registrationId=" + res.Registration.ID + "&expectedStatus=" + res.Registration.Status + "&expectedWarnBeforeLeave=false"
	deleted := gameCall(c, "DELETE", leave, uuid.NewString(), "")
	var left roster.RosterResult
	if deleted.Code != 200 || json.Unmarshal(deleted.Body.Bytes(), &left) != nil || left.Registration == nil ||
		left.Registration.ID != res.Registration.ID || left.Registration.Status != "LEFT" ||
		left.Roster.MainCount != 1 || left.Roster.WaitingCount != 0 || left.RosterVersion != 3 {
		t.Fatalf("incorrect lineup after leave: %d %s", deleted.Code, deleted.Body)
	}
	var isolated bool
	err = pool.QueryRow(ctx, `
		SELECT (SELECT status='MAIN' FROM registration WHERE id=$1)
			AND (SELECT schedule_revision=0 FROM team WHERE id=$2)
			AND NOT EXISTS (SELECT FROM delivery_job WHERE team_id=$2 AND status<>'SENT')
			AND (SELECT count(*)=1 FROM delivery_job WHERE game_id=$3 AND kind='REFRESH_PIN' AND status='PENDING')
			AND (SELECT count(*) FROM delivery_job WHERE game_id=$3 AND kind='PROMOTED')=($4::boolean)::int`,
		foreign, testutil.Bridges, game, main == testutil.Dima).Scan(&isolated)
	if err != nil || !isolated {
		t.Fatalf("promotion or pin isolation: %v %v", isolated, err)
	}
}
