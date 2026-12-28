package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/LedLimon/quizzy/backend/internal/api"
	"github.com/LedLimon/quizzy/backend/internal/delivery"
	"github.com/LedLimon/quizzy/backend/internal/games"
	"github.com/LedLimon/quizzy/backend/internal/identity"
	"github.com/LedLimon/quizzy/backend/internal/storage"
	"github.com/LedLimon/quizzy/backend/internal/teams"
	"github.com/LedLimon/quizzy/backend/internal/testutil"
)

func TestPinRecoveryHTTP(t *testing.T) {
	t.Run("found current revision still needs confirmation", func(t *testing.T) { testPinRecoveryHTTP(t, true) })
	t.Run("newer publication during review", func(t *testing.T) { testPinRecoveryHTTP(t, false) })
}

func testPinRecoveryHTTP(t *testing.T, currentRevision bool) {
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
	now := func() time.Time { return time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC) }
	access := teams.Access{Pool: pool, Now: now, Members: &membership{}}
	sessions := identity.Sessions{Pool: pool, Now: now, Teams: access, BotToken: testToken}
	mux := http.NewServeMux()
	api.RegisterAuth(mux, sessions)
	api.RegisterGames(mux, sessions, games.Service{Pool: pool, Access: access})
	api.RegisterManagement(mux, sessions)
	c := client{Handler: mux}.login(t, uuid.NewString(), signed(dima, "north", now()), now().Add(time.Hour))
	const team = "/api/v1/teams/" + testutil.North
	const repair = team + "/pin/repair"
	read := func() games.Pin {
		t.Helper()
		r := gameCall(c, "GET", team+"/settings", "", "")
		var s teams.Settings
		if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &s) != nil {
			t.Fatalf("settings: %d %s", r.Code, r.Body)
		}
		return s.Pin
	}
	publish := func() games.Pin {
		t.Helper()
		post := func(path, body string, status int, out any) {
			t.Helper()
			r := gameCall(c, "POST", team+path, uuid.NewString(), body)
			if r.Code != status || json.Unmarshal(r.Body.Bytes(), out) != nil {
				t.Fatalf("%s: %d %s", path, r.Code, r.Body)
			}
		}
		var d games.Detail
		post("/games", `{"fields":{"title":"Онлайн","startsAt":"2026-12-24T17:00:00Z",
			"format":"ONLINE","instructions":"Встреча в чате"},"joinCreator":false}`, 201, &d)
		drafts := `{"drafts":[{"gameId":"` + d.Game.ID + `","expectedVersion":1}]`
		var preview games.Preview
		post("/schedule/preview", drafts+"}", 200, &preview)
		var pub games.Publication
		post("/schedule/publish", drafts+`,"expectedPreviewVersion":"`+preview.PreviewVersion+`"}`, 200, &pub)
		if settings := read(); !reflect.DeepEqual(settings, pub.Pin) {
			t.Fatalf("settings %+v differ from publication %+v", settings, pub.Pin)
		}
		return pub.Pin
	}
	// Each step creates a fresh worker. A timeout after starting creation must
	// survive a restart and any subsequent publications.
	step := func(revision, messageID int64) {
		t.Helper()
		calls := 0
		w := delivery.Worker{Pool: pool, Kind: "REFRESH_PIN", Prepare: func(_ context.Context, job delivery.Job) (delivery.Request, error) {
			var payload struct{ Revision int64 }
			if json.Unmarshal(job.Payload, &payload) != nil || payload.Revision != revision || job.PinMessageID != messageID {
				t.Fatalf("unexpected delivery: %s, message=%d", job.Payload, job.PinMessageID)
			}
			return delivery.Request{Edit: messageID != 0, Send: func(context.Context) (int64, error) {
				calls++
				if messageID == 0 {
					return 0, context.DeadlineExceeded
				}
				return messageID, nil
			}}, nil
		}}
		worked, err := w.RunOnce(ctx)
		if err != nil || worked != (revision != 0) || calls > 1 || (calls == 1) != worked {
			t.Fatalf("revision %d worked=%t calls=%d err=%v", revision, worked, calls, err)
		}
	}
	check := func(body string, status int, code string) {
		t.Helper()
		r := gameCall(c, "POST", repair, uuid.NewString(), body)
		var e struct{ Code string }
		if r.Code != status || json.Unmarshal(r.Body.Bytes(), &e) != nil || e.Code != code {
			t.Fatalf("expected %d %s, received %d %s", status, code, r.Code, r.Body)
		}
	}
	publish()
	step(1, 0)
	if currentRevision {
		p := read()
		if p.Review == nil {
			t.Fatalf("no review: %+v", p)
		}
		body := fmt.Sprintf(`{"decision":"FOUND","jobId":%q,"attempt":1,"messageId":53}`, p.Review.JobID)
		key := uuid.NewString()
		for range 2 {
			r := gameCall(c, "POST", repair, key, body)
			var pending games.Pin
			if r.Code != 202 || json.Unmarshal(r.Body.Bytes(), &pending) != nil || pending.Status != "PENDING" ||
				pending.Review != nil || pending.LastSuccessAt != nil || pending.RenderedRevision != nil || !reflect.DeepEqual(pending, read()) {
				t.Fatalf("before confirmation: %d %s", r.Code, r.Body)
			}
		}
		check(body, 409, "INVALID_STATE")
		step(1, 53)
		step(0, 0)
		if p := read(); p.Status != "DELIVERED" || p.RenderedRevision == nil || *p.RenderedRevision != 1 {
			t.Fatalf("after confirmation: %+v", p)
		}
		// An unrelated historical success must not short-circuit a new
		// decision about an unresolved, unversioned legacy creation.
		if _, err := pool.Exec(ctx, `
			INSERT INTO delivery_job(team_id, kind, dedupe_key, status, last_error)
			VALUES ($1, 'REFRESH_PIN', 'legacy', 'UNKNOWN', 'timeout')`, testutil.North); err != nil {
			t.Fatal(err)
		}
		legacy := read()
		if legacy.Review == nil {
			t.Fatal("lost unversioned pin")
		}
		check(fmt.Sprintf(`{"decision":"FOUND","jobId":%q,"attempt":0,"messageId":54}`, legacy.Review.JobID), 202, "")
		if p := read(); p.Status != "PENDING" {
			t.Fatalf("earlier success skipped the check: %+v", p)
		}
		step(1, 54)
		step(0, 0)
		return
	}
	// A historical success does not imply the old post is still present.
	if _, err := pool.Exec(ctx, `
		INSERT INTO delivery_job(team_id, kind, dedupe_key, payload, status, message_id, updated_at)
		VALUES ($1, 'REFRESH_PIN', 'deleted', '{"revision":0}', 'SENT', 47, now() - interval '1 day')`,
		testutil.North); err != nil {
		t.Fatal(err)
	}
	first := publish()
	latest := publish()
	if first.LastSuccessAt != nil || first.RenderedRevision != nil {
		t.Errorf("unbound success attributed to current chat: %+v", first)
	}
	if first.Status != "UNKNOWN" || first.Review == nil || latest.Status != "UNKNOWN" ||
		!reflect.DeepEqual(first.Review, latest.Review) || latest.ScheduleRevision != 3 {
		t.Fatalf("lost review: %+v %+v", first, latest)
	}
	step(0, 0)
	id := first.Review.JobID
	absent := `{"decision":"ABSENT","jobId":"` + id + `","attempt":1}`
	check("", 409, "INVALID_STATE")
	check(`{"decision":"ABSENT","jobId":"`+uuid.NewString()+`","attempt":1}`, 409, "INVALID_STATE")
	check(`{"decision":"ABSENT","jobId":"`+id+`","attempt":1,"messageId":5}`, 422, "VALIDATION_ERROR")
	check(`{"decision":"FOUND","jobId":"`+id+`","attempt":1,"messageId":0}`, 422, "VALIDATION_ERROR")
	checkError(t, gameCall(c, "POST", "/api/v1/teams/"+testutil.Bridges+"/pin/repair", uuid.NewString(), absent), 403, "ROLE_REQUIRED")
	key := uuid.NewString()
	for range 2 {
		r := gameCall(c, "POST", repair, key, absent)
		var p games.Pin
		if r.Code != 202 || json.Unmarshal(r.Body.Bytes(), &p) != nil || p.Status != "PENDING" || p.Review != nil {
			t.Fatalf("retry: %d %s", r.Code, r.Body)
		}
	}
	check(absent, 409, "INVALID_STATE")
	step(3, 0)
	current := read()
	if current.Review == nil || current.Review.JobID == id || current.Review.Attempt != 1 {
		t.Fatalf("stale revision retried: %+v", current)
	}
	id = current.Review.JobID
	retry := fmt.Sprintf(`{"decision":"ABSENT","jobId":%q,"attempt":1}`, id)
	check(retry, 202, "")
	step(3, 0)
	check(retry, 409, "INVALID_STATE")
	check(fmt.Sprintf(`{"decision":"FOUND","jobId":%q,"attempt":1,"messageId":87}`, id), 409, "INVALID_STATE")
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		return teams.MigrateChat(ctx, tx, -1000000000001, -1000000000911)
	}); err != nil {
		t.Fatal(err)
	}
	check(fmt.Sprintf(`{"decision":"FOUND","jobId":%q,"attempt":2,"messageId":87}`, id), 409, "INVALID_STATE")
	check(fmt.Sprintf(`{"decision":"ABSENT","jobId":%q,"attempt":2}`, id), 409, "INVALID_STATE")
	moved := read()
	if moved.Review == nil || moved.Review.JobID == id || moved.Review.Attempt != 2 {
		t.Fatalf("missing new chat check: %+v", moved)
	}
	id = moved.Review.JobID
	publish()
	step(0, 0)
	check(fmt.Sprintf(`{"decision":"FOUND","jobId":%q,"attempt":2,"messageId":87}`, id), 202, "")
	step(4, 87)
	step(0, 0)
	if p := read(); p.Status != "DELIVERED" || p.RenderedRevision == nil || *p.RenderedRevision != 4 || p.Review != nil {
		t.Fatalf("after edit: %+v", p)
	}
}
