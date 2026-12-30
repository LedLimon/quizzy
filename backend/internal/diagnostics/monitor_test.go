package diagnostics

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/LedLimon/quizzy/backend/internal/catalog"
	"github.com/LedLimon/quizzy/backend/internal/testutil"
)

type stub struct{ catalog.QuizProvider }

func (stub) Code() string { return "private-provider" }

func capture(t *testing.T) *bytes.Buffer {
	t.Helper()
	var out bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&out, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	return &out
}

func checkPrivate(t *testing.T, data string) {
	t.Helper()
	for _, value := range []string{"private", "5000000003", "1000000000001", "Север", "Дима", "Квиз"} {
		if strings.Contains(data, value) {
			t.Fatal("sensitive diagnostic output")
		}
	}
}

func TestLogRedaction(t *testing.T) {
	old, writer := slog.Default(), log.Writer()
	t.Cleanup(func() { slog.SetDefault(old); log.SetOutput(writer) })
	var out bytes.Buffer
	Configure(&out)
	log.Print("private")
	mux := http.NewServeMux()
	mux.HandleFunc("GET /teams/{teamId}/", func(http.ResponseWriter, *http.Request) {})
	handler := HTTP(mux)
	for _, path := range []string{"/teams/private", "/teams/private/", "/teams//private%20/path", "/private"} {
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", path, nil))
	}
	checkPrivate(t, out.String())
	if strings.Count(out.String(), "requestId") != 5 {
		t.Fatal("missing sanitized logs")
	}
}

func TestCancellationCause(t *testing.T) {
	out := capture(t)
	Failure("", "api", errors.Join(errors.New("private"), context.Canceled))
	checkPrivate(t, out.String())
	var event struct{ Cause string }
	if err := json.Unmarshal(out.Bytes(), &event); err != nil || event.Cause != "canceled" {
		t.Fatalf("expected a canceled operation, got %s", out)
	}
}

func TestSignalsBookingCheck(t *testing.T) {
	ctx := t.Context()
	db, game := testutil.RegistrationGame(t)
	out := capture(t)
	m := monitor{db: db}
	_, err := db.Exec(ctx, `
		INSERT INTO delivery_job(team_id,game_id,kind,dedupe_key,attempts,created_at,run_at,payload)
		SELECT team_id,id,'BOOKING_CHECK','retry',3,now()-interval '1 day',now()+interval '1 min',
			jsonb_build_object('scheduledAt',now()-interval '150 sec','private','private') FROM game
		UNION ALL SELECT team_id,id,'BOOKING_CHECK','legacy',0,now(),now()-interval '1 sec',NULL FROM game
		UNION ALL SELECT team_id,id,'BOOKING_CHECK','future',0,now(),now()+interval '1 day',NULL FROM game`)
	if err != nil {
		t.Fatal(err)
	}
	m.sample(ctx)
	checkPrivate(t, out.String())
	if strings.Contains(out.String(), "NOTIFICATION_LAG") {
		t.Fatal("internal work counted as external delivery")
	}
	var alerted bool
	dec := json.NewDecoder(out)
	for dec.More() {
		var event struct {
			Msg, Code, TeamID, GameID string
			Items                     int
			Seconds                   float64
		}
		if err := dec.Decode(&event); err != nil {
			t.Fatal(err)
		}
		if event.Msg == "alert" && event.Code == "BOOKING_CHECK_LAG" {
			alerted = true
			if event.TeamID != testutil.North || event.GameID != game || event.Items != 2 || event.Seconds < 150 || event.Seconds > 300 {
				t.Fatalf("wrong booking lag: %+v", event)
			}
		}
	}
	if !alerted {
		t.Fatal("retry hid overdue booking check")
	}
	if _, err := db.Exec(ctx, `UPDATE delivery_job SET status='SENT' WHERE dedupe_key='retry';
		UPDATE delivery_job SET status='SUPERSEDED' WHERE dedupe_key='legacy'`); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	m.sample(ctx)
	if strings.Contains(out.String(), "BOOKING_CHECK_LAG") || strings.Contains(out.String(), "FAILED") {
		t.Fatal("booking check lag did not clear")
	}
}

func TestSignals(t *testing.T) {
	ctx := t.Context()
	db, game := testutil.RegistrationGame(t)
	out := capture(t)
	_, err := db.Exec(ctx, `
		UPDATE team SET schedule_revision=2,bot_can_deliver=false WHERE public_key='north';
		INSERT INTO delivery_job(team_id,game_id,kind,dedupe_key,status,created_at,run_at,payload,last_error)
		SELECT team_id,id,'REFRESH_PIN','old','SUPERSEDED',now()-interval '75 sec',now(),'{"revision":1}'::jsonb,NULL FROM game
		UNION ALL SELECT team_id,id,'REFRESH_PIN','new','PENDING',now(),now(),'{"revision":2}',NULL FROM game
		UNION ALL SELECT team_id,id,'REMINDER','late','PENDING',now()-interval '1 day',now()+interval '1 min',
			jsonb_build_object('scheduledAt',now()-interval '121 sec'),'private' FROM game
		UNION ALL SELECT team_id,id,'REMINDER','unknown','UNKNOWN',now(),now(),NULL,'private' FROM game;
		INSERT INTO delivery_job(team_id,kind,dedupe_key,run_at)
			SELECT id,'REMINDER','future',now()+interval '1 day' FROM team WHERE public_key='bridges';
		INSERT INTO telegram_chat_conflict VALUES (-1,-2,now());
		INSERT INTO import_run(provider,city,time_zone,from_inclusive,to_exclusive,started_at,finished_at,status)
			VALUES('private-provider','private-city','UTC',now(),now()+interval '1 day',
				now()-interval '6 hours',now()-interval '5 hours','OK')`)
	if err != nil {
		t.Fatal(err)
	}
	feed := catalog.Feed{Provider: stub{}, City: catalog.City{Name: "private-city"}, MinInterval: 3 * time.Hour}
	m := monitor{db: db, interval: time.Hour, feeds: []catalog.Feed{feed}, started: time.Now()}
	m.sample(ctx)
	checkPrivate(t, out.String())
	if strings.Contains(out.String(), testutil.Bridges) {
		t.Fatal("healthy team reported")
	}
	required := map[string]bool{"PIN_LAG": false, "NOTIFICATION_LAG": false, "ACCESS_DENIED": false, "CHAT_CONFLICT": false, "UNKNOWN": false, "IMPORT_MISSED": false}
	var metricID, alertID string
	dec := json.NewDecoder(out)
	for dec.More() {
		var event struct {
			Msg, RequestID, Code, TeamID, GameID string
			Seconds                              float64
			Goroutines, GoMemoryBytes            int
			PoolWaitSecondsTotal                 *float64
		}
		if err := dec.Decode(&event); err != nil {
			t.Fatal(err)
		}
		if event.Code == "FAILED" || uuid.Validate(event.RequestID) != nil {
			t.Fatalf("unexpected failure or missing request ID: %+v", event)
		}
		if event.Goroutines > 0 && event.GoMemoryBytes > 0 && event.PoolWaitSecondsTotal != nil {
			required["runtime"] = true
		}
		if event.Code == "PIN_LAG" {
			if event.TeamID != testutil.North || event.GameID != game || event.Seconds < 75 {
				t.Fatal("wrong pin context")
			}
			if event.Msg == "metric" {
				metricID = event.RequestID
			} else {
				alertID = event.RequestID
			}
		}
		if event.Msg == "alert" {
			required[event.Code] = true
		}
	}
	if metricID == "" || alertID != metricID || !required["runtime"] {
		t.Fatal("missing correlation or process metrics")
	}
	for code, ok := range required {
		if !ok {
			t.Errorf("missing %s", code)
		}
	}

	_, err = db.Exec(ctx, `
		UPDATE delivery_job SET status='SENT',message_id=42 WHERE dedupe_key='new';
		INSERT INTO delivery_attempt(job_id,attempt,chat_id)
			SELECT j.id,0,t.chat_id FROM delivery_job j JOIN team t ON t.id=j.team_id WHERE dedupe_key='new';
		UPDATE delivery_job SET status='SUPERSEDED' WHERE dedupe_key IN ('late','unknown');
		UPDATE team SET bot_can_deliver=true;
		DELETE FROM telegram_chat_conflict;
		UPDATE import_run SET started_at=now()-interval '5 hours'`)
	if err != nil {
		t.Fatal(err)
	}
	out.Reset()
	m.sample(ctx)
	if strings.Contains(out.String(), `"level":"WARN"`) || strings.Contains(out.String(), "FAILED") {
		t.Fatal("resolved or premature alert")
	}

	// Revision 4 reached a separate post while revision 3 is still missing.
	_, err = db.Exec(ctx, `
		UPDATE team SET schedule_revision=4 WHERE public_key='north';
		INSERT INTO publication(team_id,chat_id,message_id,format,revision,rendered_revision)
			SELECT id,chat_id,43,'text',3,2 FROM team WHERE public_key='north'
			UNION ALL SELECT id,chat_id,44,'text',4,4 FROM team WHERE public_key='north';
		INSERT INTO delivery_job(team_id,publication_id,kind,dedupe_key,status,created_at,payload)
			SELECT team_id,id,'REFRESH_PIN','delayed','PENDING',now()-interval '90 sec','{"revision":3}'
			FROM publication WHERE message_id=43;
		WITH sent AS (
			INSERT INTO delivery_job(team_id,publication_id,kind,dedupe_key,status,attempts,payload,message_id)
				SELECT team_id,id,'REFRESH_PIN','later','SENT',1,'{"revision":4}',message_id
				FROM publication WHERE message_id=44 RETURNING id,team_id
		)
		INSERT INTO delivery_attempt(job_id,attempt,chat_id)
			SELECT s.id,1,t.chat_id FROM sent s JOIN team t ON t.id=s.team_id`)
	if err != nil {
		t.Fatal(err)
	}
	out.Reset()
	m.sample(ctx)
	if !strings.Contains(out.String(), "PIN_LAG") || !strings.Contains(out.String(), `"level":"WARN"`) {
		t.Fatal("second publication masked a delayed edit")
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /teams/{teamId}/games/{gameId}", func(w http.ResponseWriter, r *http.Request) {
		LookupFailure(db)(r.Context(), -1000000000001)
		w.WriteHeader(503)
	})
	r := httptest.NewRequest("GET", "/teams/"+testutil.North+"/games/"+game+"?token=private", nil)
	r.Header.Set("X-Request-ID", "private")
	w := httptest.NewRecorder()
	out.Reset()
	HTTP(mux).ServeHTTP(w, r)
	id := w.Header().Get("X-Request-ID")
	if uuid.Validate(id) != nil || strings.Count(out.String(), id) != 2 || strings.Count(out.String(), testutil.North) != 2 ||
		!strings.Contains(out.String(), "MEMBERSHIP_UNAVAILABLE") {
		t.Fatal("membership correlation")
	}
	Failure("", "startup", errors.New("private"))
	checkPrivate(t, out.String())

	// A lock on the queue must not hide runtime or lock metrics.
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "LOCK TABLE delivery_job IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	blocked, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); _, _ = db.Exec(blocked, "SELECT 1 FROM delivery_job") }()
	defer func() { cancel(); <-done }()
	for {
		var waiting bool
		if err := db.QueryRow(blocked, "SELECT EXISTS (SELECT FROM pg_stat_activity WHERE datname=current_database() AND wait_event_type='Lock')").Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	out.Reset()
	m.sample(ctx)
	for _, s := range []string{"DB_BLOCKED", "goMemoryBytes", "FAILED"} {
		if !strings.Contains(out.String(), s) {
			t.Errorf("missing %s under lock", s)
		}
	}
}
