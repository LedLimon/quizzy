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
	repair := team + "/pin/repair"
	read := func() games.Pin {
		t.Helper()
		r := gameCall(c, "GET", team+"/settings", "", "")
		var s teams.Settings
		if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &s) != nil {
			t.Fatalf("settings: %d %s", r.Code, r.Body)
		}
		return s.Pin
	}
	get := func(id string) games.Publication {
		t.Helper()
		r := gameCall(c, "GET", team+"/publications", "", "")
		var list struct{ Items []games.Publication }
		if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &list) != nil {
			t.Fatalf("publications: %d %s", r.Code, r.Body)
		}
		for _, p := range list.Items {
			if p.ID == id && p.Delivery != nil {
				return p
			}
		}
		t.Fatalf("no publication %q in %s", id, r.Body)
		return games.Publication{}
	}
	publish := func() games.Publication {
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
		if pub.ID == "" || pub.Delivery == nil || pub.Delivery.Status != "PENDING" || !reflect.DeepEqual(pub, get(pub.ID)) {
			t.Fatalf("missing new publication: %+v", pub)
		}
		return pub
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
	first := publish()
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
			INSERT INTO delivery_job(team_id, publication_id, kind, dedupe_key, status, last_error)
			VALUES ($1, $2, 'REFRESH_PIN', 'legacy', 'UNKNOWN', 'timeout')`, testutil.North, first.ID); err != nil {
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
	// An unrelated publication must be deliverable while the first is UNKNOWN.
	first = get(first.ID)
	second := publish()
	if first.Delivery.Status != "UNKNOWN" || first.Delivery.Review == nil || first.ID == second.ID || !reflect.DeepEqual(first, get(first.ID)) {
		t.Fatal("new publication changed the earlier review")
	}
	step(2, 0)
	second = get(second.ID)
	if second.Delivery.Review == nil {
		t.Fatal("missing second review")
	}
	step(0, 0)
	id := first.Delivery.Review.JobID
	absent := `{"decision":"ABSENT","jobId":"` + id + `","attempt":1}`
	check("", 409, "INVALID_STATE")
	check(absent, 409, "INVALID_STATE")
	repair = team + "/publications/" + second.ID + "/repair"
	check(absent, 409, "INVALID_STATE")
	secondBody := fmt.Sprintf(`{"decision":"FOUND","jobId":%q,"attempt":1,"messageId":62}`, second.Delivery.Review.JobID)
	check(secondBody, 202, "")
	step(2, 62)
	second = get(second.ID)
	if second.Delivery.Status != "DELIVERED" || *second.Delivery.MessageID != 62 || !reflect.DeepEqual(first, get(first.ID)) {
		t.Fatal("reviews not independent")
	}
	repair = team + "/publications/" + first.ID + "/repair"
	check(fmt.Sprintf(`{"decision":"FOUND","jobId":%q,"attempt":1,"messageId":62}`, id), 409, "INVALID_STATE")
	check("", 409, "INVALID_STATE")
	check(`{"decision":"ABSENT","jobId":"`+uuid.NewString()+`","attempt":1}`, 409, "INVALID_STATE")
	check(`{"decision":"ABSENT","jobId":"`+id+`","attempt":1,"messageId":5}`, 422, "VALIDATION_ERROR")
	check(`{"decision":"FOUND","jobId":"`+id+`","attempt":1,"messageId":0}`, 422, "VALIDATION_ERROR")
	checkError(t, gameCall(c, "POST", "/api/v1/teams/"+testutil.Bridges+"/pin/repair", uuid.NewString(), absent), 403, "ROLE_REQUIRED")
	key := uuid.NewString()
	for range 2 {
		r := gameCall(c, "POST", repair, key, absent)
		var p games.Publication
		if r.Code != 202 || json.Unmarshal(r.Body.Bytes(), &p) != nil || p.ID != first.ID || p.Delivery.Status != "PENDING" || p.Delivery.Review != nil {
			t.Fatalf("retry: %d %s", r.Code, r.Body)
		}
	}
	check(absent, 409, "INVALID_STATE")
	step(1, 0)
	if !reflect.DeepEqual(second, get(second.ID)) {
		t.Fatal("retry changed the second post")
	}
	current := get(first.ID)
	if current.Delivery.Review == nil || current.Delivery.Review.Attempt != 2 {
		t.Fatal("missing retry")
	}
	check(absent, 409, "INVALID_STATE")
	check(fmt.Sprintf(`{"decision":"FOUND","jobId":%q,"attempt":1,"messageId":87}`, id), 409, "INVALID_STATE")
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		return teams.MigrateChat(ctx, tx, -1000000000001, -1000000000911)
	}); err != nil {
		t.Fatal(err)
	}
	check(fmt.Sprintf(`{"decision":"FOUND","jobId":%q,"attempt":2,"messageId":87}`, id), 409, "INVALID_STATE")
	check(fmt.Sprintf(`{"decision":"ABSENT","jobId":%q,"attempt":2}`, id), 409, "INVALID_STATE")
	moved := get(first.ID).Delivery.Review
	if moved == nil || moved.JobID == id || moved.Attempt != 2 {
		t.Fatalf("missing new chat check: %+v", moved)
	}
	check(fmt.Sprintf(`{"decision":"FOUND","jobId":%q,"attempt":2,"messageId":87}`, moved.JobID), 202, "")
	step(1, 87)
	if p := get(first.ID); p.Delivery.Status != "DELIVERED" || p.Delivery.MessageID == nil || *p.Delivery.MessageID != 87 || p.Delivery.Review != nil {
		t.Fatalf("after edit: %+v", p)
	}
}
