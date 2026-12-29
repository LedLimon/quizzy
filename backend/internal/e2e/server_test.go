//go:build e2e

// Playwright compiles this test as a standalone binary. Only the supervisor
// owns the Testcontainer. Restarting the HTTP process preserves no Go state.
package e2e

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/LedLimon/quizzy/backend/internal/app"
	"github.com/LedLimon/quizzy/backend/internal/config"
	"github.com/LedLimon/quizzy/backend/internal/delivery"
	"github.com/LedLimon/quizzy/backend/internal/games"
	"github.com/LedLimon/quizzy/backend/internal/storage"
	"github.com/LedLimon/quizzy/backend/internal/teams"
	"github.com/LedLimon/quizzy/backend/internal/telegram"
	"github.com/LedLimon/quizzy/backend/internal/testutil"
	"github.com/LedLimon/quizzy/backend/internal/testutil/catalogweek"
)

var serve = flag.Bool("serve", false, "start only the Mini App HTTP process")

func TestMiniApp(t *testing.T) {
	input := bufio.NewScanner(os.Stdin)
	if *serve {
		if !input.Scan() {
			t.Fatal("missing test database")
		}
		serveApp(t, input.Text(), input)
		return
	}

	dsn := testutil.Postgres(t)
	db, err := storage.Open(t.Context(), dsn)
	check(t, err)
	defer db.Close()
	check(t, storage.Migrate(t.Context(), db))

	stop := startApp(t, dsn, "0")
	defer func() { stop() }()
	startedAt, err := time.Parse(time.RFC3339, os.Getenv("E2E_WEEK_NOW"))
	check(t, err)
	week := catalogweek.New(startedAt)
	for input.Scan() {
		command, arg, _ := strings.Cut(input.Text(), " ")
		switch command {
		case "timers":
			at, err := time.Parse(time.RFC3339, arg)
			check(t, err)
			runTimers(t, db, at)
			fmt.Println("e2e timers")
		case "kickoff":
			game, minutes, _ := strings.Cut(arg, " ")
			tag, err := db.Exec(t.Context(), `UPDATE game SET starts_at=date_trunc('second',clock_timestamp())+make_interval(mins=>$2::text::int)
				WHERE id=$1 AND status='PUBLISHED' AND ends_at IS NULL`, game, minutes)
			check(t, err)
			if tag.RowsAffected() != 1 {
				t.Fatal("expected one upcoming game")
			}
			fmt.Println("e2e kickoff")
		case "catalog":
			week.Import(t, db, arg)
			fmt.Println("e2e catalog")
		case "deadline":
			// Move the existing deadline and its scheduled check together.
			// The production worker must still create and deliver the warning.
			tag, err := db.Exec(t.Context(), `WITH due AS (
				UPDATE game SET booking_deadline_at=now()-interval '1 second'
				WHERE id=$1 AND status='PUBLISHED' AND booking_deadline_at>now()
				RETURNING id, timing_version, booking_deadline_at)
				UPDATE delivery_job j SET run_at=d.booking_deadline_at FROM due d
				WHERE j.game_id=d.id AND j.kind='BOOKING_CHECK' AND j.status='PENDING'
				  AND j.payload->>'ruleId'='deadline' AND j.payload->>'timingVersion'=d.timing_version::text`, arg)
			check(t, err)
			if tag.RowsAffected() != 1 {
				t.Fatal("expected one scheduled deadline check")
			}
			waitFor(t, db, "deadline warning", `SELECT EXISTS (SELECT FROM delivery_job
				WHERE game_id=$1 AND kind='BOOKING_DEADLINE' AND status='SENT')`, arg)
			fmt.Println("e2e deadline")
		case "slots":
			game, previousStart, _ := strings.Cut(arg, " ")
			waitFor(t, db, "reminder slots after rescheduling or cancellation", `
				SELECT EXISTS (SELECT FROM delivery_job WHERE game_id=g.id AND kind='REMINDER'
					AND status='SUPERSEDED' AND ($2::text='' OR (
						payload->>'ruleId'='twoHoursBefore' AND payload->>'timingVersion'<>g.timing_version::text
						AND run_at=nullif($2::text,'')::timestamptz-interval '2 hours')))
				AND NOT EXISTS (SELECT FROM delivery_job WHERE game_id=g.id AND kind='REMINDER'
					AND payload->>'ruleId' NOT LIKE 'manual:%'
					AND status<>'SUPERSEDED' AND (g.status='CANCELLED' OR payload->>'timingVersion'<>g.timing_version::text))
				AND (g.status='CANCELLED' OR EXISTS (SELECT FROM delivery_job WHERE game_id=g.id
					AND kind='REMINDER' AND status='PENDING' AND payload->>'ruleId'='twoHoursBefore' AND run_at=g.starts_at-interval '2 hours'))
				FROM game g WHERE id=$1`, game, previousStart)
			fmt.Println("e2e slots")
		case "recovered":
			waitFor(t, db, "administrator recovery audit", `SELECT count(*)=1 FROM audit_log
				WHERE team_id=$1 AND action='ADMIN_RECOVERED'`, arg)
			fmt.Println("e2e recovered")
		case "finish":
			// Only advance the start time. The running lifecycle worker
			// freezes registrations and archives the game as in production.
			_, err := db.Exec(t.Context(), `UPDATE game SET starts_at=now()-interval '4 hours'
				WHERE id=$1 AND status='PUBLISHED' AND ends_at IS NULL`, arg)
			check(t, err)
			waitFor(t, db, "archived game", "SELECT status='FINISHED' FROM game WHERE id=$1", arg)
			fmt.Println("e2e finished")
		case "race":
			race(t, db, arg)
			fmt.Println("e2e contended")
		case "idle":
			waitFor(t, db, "inbox and deliveries", `
				SELECT NOT EXISTS (SELECT FROM telegram_inbox WHERE status <> 'DONE')
				   AND NOT EXISTS (SELECT FROM telegram_setup_hint WHERE status <> 'SENT')
				   AND NOT EXISTS (SELECT FROM delivery_job WHERE status NOT IN ('SENT','SUPERSEDED')
					AND kind NOT IN ('REMINDER','BOOKING_CHECK'))`)
			fmt.Println("e2e idle")
		case "pending":
			// Don't stop during a send. Observe the persisted retry and the
			// completed notification before disconnecting the old process.
			waitFor(t, db, "failed publication edit and promotion", `
				SELECT EXISTS (SELECT FROM delivery_job WHERE kind='REFRESH_PIN' AND game_id=$1
					AND status='PENDING' AND last_error='temporary failure' AND attempts>0)
				   AND EXISTS (SELECT FROM delivery_job WHERE kind='PROMOTED' AND game_id=$1 AND status='SENT')`, arg)
			fmt.Println("e2e pending")
		case "restart":
			stop()
			stop = startApp(t, dsn, arg)
		case "verify":
			var ok bool
			check(t, db.QueryRow(t.Context(), `
				SELECT (SELECT sum(promotion_number) FROM registration)=1
				   AND (SELECT count(*) FROM delivery_job WHERE kind='PROMOTED')=1
				   AND EXISTS (SELECT FROM delivery_job j JOIN publication p ON p.team_id=j.team_id AND p.id=j.publication_id
					WHERE j.kind='REFRESH_PIN' AND j.game_id=$1 AND j.status='SENT'
					AND j.payload->>'revision'=p.revision::text AND j.message_id=p.message_id AND j.attempts>1)
				   AND (SELECT count(*) FROM registration WHERE game_id=$1)=7`, arg).Scan(&ok))
			if !ok {
				t.Fatal("expected seven registrations, one promotion and a retried edit")
			}
			fmt.Println("e2e verified")
		default:
			t.Fatal("unknown fixture command")
		}
	}
	check(t, input.Err())
}

// Only advance the booking and notification clocks. Authentication, webhook
// leases and the running browser still use real time. Drain the actual slots,
// including any superseded by a move, without rewriting their deadlines.
func runTimers(t *testing.T, db *pgxpool.Pool, at time.Time) {
	t.Helper()
	now := func() time.Time { return at }
	service := games.Service{Pool: db, Access: teams.Access{Now: now}}
	check(t, service.ProcessBookingChecks(t.Context()))
	client := telegram.Client{BotID: 1001, Membership: telegram.Membership{Token: "probe", Transport: &localBot{}}}
	worker := delivery.NotificationSender{
		Now: now, MiniAppURL: "https://t.me/quizzy_fixture_bot/probe",
		Send: client.SendNotification, Offer: client.DeliverOffer,
	}.Worker(db)
	for range 100 {
		worked, err := worker.RunOnce(t.Context())
		check(t, err)
		if !worked {
			return
		}
	}
	t.Fatal("notification queue did not drain")
}

func race(t *testing.T, db *pgxpool.Pool, game string) {
	ctx := t.Context()
	tx, err := db.Begin(ctx)
	check(t, err)
	defer tx.Rollback(ctx)
	var pid int
	check(t, tx.QueryRow(ctx, "SELECT pg_backend_pid() FROM game WHERE id=$1 FOR UPDATE", game).Scan(&pid))
	fmt.Println("e2e locked")
	// The second writer can be queued behind the first, not directly
	// behind us. Follow both lock edges before releasing the row.
	waitFor(t, db, "two writers waiting for the game", `
		WITH RECURSIVE blocked(pid) AS (
			SELECT $1::int
			UNION
			SELECT a.pid FROM pg_stat_activity a JOIN blocked b ON b.pid=ANY(pg_blocking_pids(a.pid))
			WHERE a.datname=current_database() AND a.wait_event_type='Lock'
		)
		SELECT count(*) >= 3 FROM blocked`, pid)
}

func waitFor(t *testing.T, db *pgxpool.Pool, state, query string, args ...any) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	for {
		var ok bool
		if err := db.QueryRow(ctx, query, args...).Scan(&ok); err != nil {
			t.Fatalf("waiting for %s: %v", state, err)
		}
		if ok {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func startApp(t *testing.T, dsn, port string) func() {
	exe, err := os.Executable()
	check(t, err)
	cmd := exec.CommandContext(t.Context(), exe, "-serve")
	cmd.Env = append(os.Environ(), "E2E_PORT="+port)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	in, err := cmd.StdinPipe()
	check(t, err)
	check(t, cmd.Start())
	_, err = fmt.Fprintln(in, dsn)
	check(t, err)
	return func() {
		in.Close()
		if err := cmd.Wait(); err != nil {
			t.Errorf("HTTP process: %v", err)
		}
	}
}

// The only outbound HTTP transport in the child process. No proxy, real
// Telegram endpoint or environment-supplied bot credentials are used.
type localBot struct{ transport http.Transport }

func (b *localBot) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Host != "api.telegram.org" || !strings.HasPrefix(req.URL.Path, "/botprobe/") {
		return nil, errors.New("unexpected outbound request")
	}
	r := req.Clone(req.Context())
	r.URL.Scheme = "http"
	r.URL.Host = net.JoinHostPort("127.0.0.1", os.Getenv("E2E_BOT_PORT"))
	r.Host = r.URL.Host
	return b.transport.RoundTrip(r)
}

func serveApp(t *testing.T, dsn string, input *bufio.Scanner) {
	http.DefaultTransport = &localBot{}
	db, err := storage.Open(t.Context(), dsn)
	check(t, err)
	defer db.Close()
	cfg := config.Config{
		Env: "test", ExternalDeliveryEnabled: true, TelegramUpdateMode: "webhook",
		TelegramBotToken: "probe", TelegramBotUsername: "quizzy_fixture_bot", MiniAppShortName: "probe",
		TelegramWebhookSecret: "local-webhook", PinFormat: os.Getenv("E2E_PIN_FORMAT"),
	}
	mux := app.New(db, cfg, time.Now)
	mux.Handle("GET /", http.FileServer(http.Dir("dist")))
	srv := httptest.NewUnstartedServer(mux)
	if port := os.Getenv("E2E_PORT"); port != "0" {
		srv.Listener.Close()
		srv.Listener, err = net.Listen("tcp", net.JoinHostPort("127.0.0.1", port))
		check(t, err)
	}
	cfg.PublicBaseURL = "https://" + srv.Listener.Addr().String()
	stop, err := app.StartTelegram(t.Context(), mux, db, cfg)
	check(t, err)
	defer stop()
	defer app.StartLifecycle(t.Context(), db, time.Now)()
	srv.StartTLS()
	defer srv.Close()
	fmt.Println("e2e", srv.URL)
	input.Scan() // EOF when the supervisor stops or exits.
	check(t, input.Err())
}

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
