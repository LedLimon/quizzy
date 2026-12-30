package delivery_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/LedLimon/quizzy/backend/internal/delivery"
	"github.com/LedLimon/quizzy/backend/internal/roster"
	"github.com/LedLimon/quizzy/backend/internal/storage"
	"github.com/LedLimon/quizzy/backend/internal/teams"
	"github.com/LedLimon/quizzy/backend/internal/testutil"
	"github.com/LedLimon/quizzy/backend/migrations"
)

type present struct{}

func (present) IsMember(context.Context, int64, int64) (bool, error) { return true, nil }

const groupID int64 = -1000000000001

func TestNotificationSenderUpgrade(t *testing.T) {
	ctx := t.Context()
	pool, err := storage.Open(ctx, testutil.Postgres(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	db := stdlib.OpenDBFromPool(pool)
	defer db.Close()
	provider, err := goose.NewProvider(goose.DialectPostgres, db, migrations.Files)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(ctx, 23); err != nil {
		t.Fatal(err)
	}
	testutil.TwoTeams(t, pool)
	_, err = pool.Exec(ctx, `
		WITH g AS (
			INSERT INTO game(team_id,title,starts_at,time_zone,details,min_to_book,capacity,waitlist_enabled,reminders,status)
			VALUES ($1,'Квиз',now()+interval '1 day','UTC','{}',1,1,true,'{}','PUBLISHED') RETURNING id,team_id
		), r AS (
			INSERT INTO registration(team_id,game_id,member_id,added_by,status,queue_seq,promoted_at)
			SELECT g.team_id,g.id,m.id,m.id,'MAIN',1,now() FROM g JOIN team_member m ON m.team_id=g.team_id
			WHERE m.user_id=$2 RETURNING *
		)
		INSERT INTO delivery_job(team_id,game_id,kind,dedupe_key,payload)
		SELECT team_id,game_id,'PROMOTED','promoted:'||id,jsonb_build_object('registrationId',id,'memberId',member_id)
		FROM r`, testutil.North, testutil.Dima)
	if err != nil {
		t.Fatal(err)
	}
	if err := storage.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	var sent int
	sender := delivery.NotificationSender{MiniAppURL: "https://t.me/quiz_bot/demo", Send: func(_ context.Context, id int64, text string) (int64, error) {
		if id != groupID || !strings.Contains(text, "tg://user?id=5000000003") {
			t.Fatal(id, text)
		}
		sent++
		return 17, nil
	}}
	for _, want := range []bool{true, false} {
		if got, err := sender.Worker(pool).RunOnce(ctx); err != nil || got != want {
			t.Fatal(got, err)
		}
	}
	if sent != 1 {
		t.Fatalf("legacy promotion sent %d times", sent)
	}
}

func TestNotificationSender(t *testing.T) {
	ctx := t.Context()
	pool, game := testutil.RegistrationGame(t)
	svc := roster.Service{DB: pool, Access: teams.Access{Pool: pool, Members: present{}, Now: time.Now}}
	type post struct {
		chat int64
		text string
	}
	var sent []post
	var sendErr error
	sender := delivery.NotificationSender{MiniAppURL: "https://t.me/quiz_bot/demo", Send: func(_ context.Context, id int64, text string) (int64, error) {
		sent = append(sent, post{id, text})
		if sendErr != nil {
			return 0, sendErr
		}
		return 42, nil
	}}
	worker := sender.Worker(pool)
	exec := func(t *testing.T, sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	check := func(t *testing.T, sql string, args ...any) {
		t.Helper()
		var ok bool
		if err := pool.QueryRow(ctx, sql, args...).Scan(&ok); err != nil || !ok {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	step := func(t *testing.T, want bool) {
		t.Helper()
		if got, err := worker.RunOnce(ctx); err != nil || got != want {
			t.Fatalf("work=%v want %v err=%v", got, want, err)
		}
	}
	cmd := func() roster.Command {
		return roster.Command{Caller: roster.Callback(testutil.Dima), TeamID: testutil.North, GameID: game, Key: uuid.NewString()}
	}
	member := func(t *testing.T, name string) string {
		t.Helper()
		var id string
		if err := pool.QueryRow(ctx, "SELECT id FROM team_member WHERE team_id=$1 AND display_name=$2", testutil.North, name).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	captain := member(t, "Дима")
	join := func(t *testing.T, add *roster.Addition) string {
		t.Helper()
		got, err := svc.Join(ctx, roster.JoinCommand{Command: cmd(), Add: add})
		if err != nil {
			t.Fatal(err)
		}
		return got.Registration.ID
	}
	expand := func(t *testing.T, n int) {
		t.Helper()
		change := roster.LimitsCommand{Command: cmd(), ExpectedVersion: 1, Capacity: n, WaitlistEnabled: true}
		for range 2 {
			if _, err := svc.ChangeLimits(ctx, change); err != nil {
				t.Fatal(err)
			}
		}
	}
	shortfall := func(t *testing.T) {
		t.Helper()
		join(t, nil)
		exec(t, "UPDATE game SET capacity=2,min_to_book=2,booking_status='REQUESTED'")
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { return roster.ReconcileBooking(ctx, tx, testutil.North, game) }); err != nil {
			t.Fatal(err)
		}
	}
	run := func(name string, test func(*testing.T)) {
		t.Run(name, func(t *testing.T) {
			sent, sendErr = nil, nil
			worker = sender.Worker(pool)
			exec(t, `
				TRUNCATE delivery_job,delivery_attempt,game_attendance,game_result,registration,captain_task,game_source_snapshot,game;
				UPDATE app_user SET can_dm=false;
				UPDATE team SET bot_can_send=true,bot_can_deliver=true;
				UPDATE team_member SET active=true;`)
			// A frozen or archived game cannot be reset between cases.
			exec(t, `INSERT INTO game(id,team_id,title,starts_at,time_zone,details,min_to_book,
				capacity,waitlist_enabled,reminders,status,captain_id)
				VALUES ($1,$2,'Игра <A> & Б','2099-01-02 22:30+00','Europe/Moscow','{}',1,1,true,'{}','PUBLISHED',$3)`,
				game, testutil.North, captain)
			test(t)
			step(t, false) // no duplicates, and no pin work taken
		})
	}

	run("only promotions reach the group without Start or username", func(t *testing.T) {
		join(t, nil)
		first := join(t, &roster.Addition{MemberID: member(t, "Юля")})
		join(t, &roster.Addition{MemberID: member(t, "Петя")})
		join(t, &roster.Addition{MemberID: member(t, "Гера")})
		expand(t, 3)
		// The legacy event has no promotionNumber. Its first key stays stable.
		exec(t, `UPDATE delivery_job SET payload=payload-'promotionNumber' WHERE dedupe_key=$1`, "promoted:"+first)
		for range 2 {
			step(t, true)
		}
		var all string
		for _, p := range sent {
			if p.chat != groupID || !strings.Contains(p.text, "Игра &lt;A&gt; &amp; Б") || !strings.Contains(p.text, "03.01.2099 01:30") ||
				!strings.Contains(p.text, "https://t.me/quiz_bot/demo?startapp=north") || strings.Contains(p.text, "Мосты") || strings.Contains(p.text, "bridges") {
				t.Fatal(p)
			}
			all += p.text
		}
		for _, part := range []string{"tg://user?id=5000000007", "tg://user?id=5000000008"} {
			if strings.Count(all, part) != 1 {
				t.Fatalf("want one %s in %s", part, all)
			}
		}
		if len(sent) != 2 || strings.Count(all, "tg://") != 2 {
			t.Fatal(all)
		}
		err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			return (delivery.Queue{}).Enqueue(ctx, tx, delivery.Job{TeamID: testutil.North, GameID: &game, Kind: "PROMOTED", DedupeKey: "promoted:" + first})
		})
		if err != nil {
			t.Fatal(err)
		}
		check(t, `SELECT count(*)=2 AND bool_and(status='SENT' AND attempts=1) FROM delivery_job WHERE kind<>'REFRESH_PIN'`)
	})
	run("legionnaire addresses inviter or game captain", func(t *testing.T) {
		join(t, nil)
		join(t, &roster.Addition{GuestName: "<a>@stranger", InvitedBy: member(t, "Юля")})
		join(t, &roster.Addition{GuestName: "Петя"})
		expand(t, 3)
		for range 2 {
			step(t, true)
		}
		if len(sent) != 2 {
			t.Fatal(sent)
		}
		for _, p := range sent {
			recipient := "5000000003"
			if strings.Contains(p.text, "&lt;a&gt;") {
				recipient = "5000000007"
			} else if !strings.Contains(p.text, "Петя") {
				t.Fatal(p)
			}
			if p.chat != groupID || strings.Count(p.text, "tg://") != 1 || !strings.Contains(p.text, "tg://user?id="+recipient) ||
				strings.Contains(p.text, "@stranger") || !strings.Contains(p.text, "легионер") {
				t.Fatal(p)
			}
		}
	})
	run("transfer after prepare changes destination", func(t *testing.T) {
		shortfall(t)
		exec(t, "UPDATE app_user SET can_dm=true WHERE telegram_user_id=5000000007")
		prepare := worker.Prepare
		worker.Prepare = func(ctx context.Context, j delivery.Job) (delivery.Request, error) {
			r, err := prepare(ctx, j)
			exec(t, `WITH moved AS (UPDATE game SET captain_id=$1 RETURNING id,captain_id)
				UPDATE captain_task c SET assignee_id=m.captain_id FROM moved m WHERE c.game_id=m.id`, member(t, "Юля"))
			return r, err
		}
		step(t, true)
		if len(sent) != 1 || sent[0].chat != 5000000007 || !strings.Contains(sent[0].text, "Юля") || strings.Contains(sent[0].text, "Дима") {
			t.Fatal(sent)
		}
		check(t, "SELECT chat_id=5000000007 FROM delivery_attempt")
	})
	run("definite DM rejection rechecks captain before group fallback", func(t *testing.T) {
		exec(t, "UPDATE app_user SET can_dm=true WHERE telegram_user_id=5000000003")
		shortfall(t)
		sendErr = delivery.ErrAccessDenied
		step(t, true)
		sendErr = nil
		check(t, "SELECT NOT can_dm FROM app_user WHERE telegram_user_id=5000000003")
		exec(t, "UPDATE game SET captain_id=$1", member(t, "Гера"))
		exec(t, "UPDATE captain_task SET assignee_id=$1", member(t, "Гера"))
		step(t, true)
		if len(sent) != 2 || sent[0].chat != testutil.DimaTelegram || sent[1].chat != groupID || !strings.Contains(sent[1].text, "tg://user?id=5000000005") {
			t.Fatal(sent)
		}
	})
	run("ambiguous DM stays unknown across restart and replay", func(t *testing.T) {
		exec(t, "UPDATE app_user SET can_dm=true")
		shortfall(t)
		sendErr = context.DeadlineExceeded
		step(t, true)
		worker = sender.Worker(pool)
		if len(sent) != 1 || sent[0].chat != testutil.DimaTelegram {
			t.Fatal(sent)
		}
		var id string
		if err := pool.QueryRow(ctx, "SELECT id FROM delivery_job WHERE kind='LOW_ROSTER' AND status='UNKNOWN'").Scan(&id); err != nil {
			t.Fatal(err)
		}
		err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			return (delivery.Review{TeamID: testutil.North, JobID: id, Attempt: 1, CheckedChatID: groupID}).Retry(ctx, tx)
		})
		if !errors.Is(err, delivery.ErrStaleReview) {
			t.Fatal(err)
		}
	})
	run("private rate limit does not pause group promotion", func(t *testing.T) {
		exec(t, "UPDATE app_user SET can_dm=true")
		shortfall(t)
		sendErr = &delivery.RateLimit{RetryAfter: time.Minute}
		step(t, true)
		sendErr = nil
		join(t, &roster.Addition{MemberID: member(t, "Юля")})
		join(t, &roster.Addition{MemberID: member(t, "Петя")})
		expand(t, 3)
		step(t, true)
		if len(sent) != 2 || sent[0].chat != testutil.DimaTelegram || sent[1].chat != groupID {
			t.Fatal(sent)
		}
		check(t, "SELECT retry_at>now() FROM delivery_attempt WHERE chat_id=$1", testutil.DimaTelegram)
	})
	run("group rate limit does not pause a private booking notice", func(t *testing.T) {
		shortfall(t)
		exec(t, "UPDATE app_user SET can_dm=true")
		exec(t, `INSERT INTO delivery_attempt(job_id,attempt,chat_id,retry_at)
			SELECT id,1,$1,now()+interval '1 minute' FROM delivery_job WHERE kind='REFRESH_PIN'`, groupID)
		step(t, true)
		if len(sent) != 1 || sent[0].chat != testutil.DimaTelegram {
			t.Fatal(sent)
		}
	})
	run("group refusal pauses further group sends until access returns", func(t *testing.T) {
		join(t, nil)
		join(t, &roster.Addition{MemberID: member(t, "Юля")})
		join(t, &roster.Addition{MemberID: member(t, "Петя")})
		expand(t, 3)
		sendErr = delivery.ErrAccessDenied
		step(t, true)
		sendErr = nil
		step(t, false)
		check(t, "SELECT NOT bot_can_send AND NOT bot_can_deliver FROM team WHERE id=$1", testutil.North)
		check(t, "SELECT count(*)=1 FROM captain_task WHERE kind='PIN_REPAIR' AND status='OPEN'")
		exec(t, "UPDATE team SET bot_can_send=true,bot_can_deliver=true WHERE id=$1", testutil.North)
		step(t, true)
		if len(sent) != 2 || sent[0].chat != groupID || sent[1].chat != groupID {
			t.Fatal(sent)
		}
	})
	run("new Start takes precedence over delayed private rejection", func(t *testing.T) {
		shortfall(t)
		exec(t, "UPDATE app_user SET can_dm=true")
		first := sender
		first.Send = func(_ context.Context, id int64, _ string) (int64, error) {
			exec(t, "UPDATE app_user SET can_dm=true, version=version+1 WHERE telegram_user_id=$1", id)
			return 0, delivery.ErrAccessDenied
		}
		worker = first.Worker(pool)
		step(t, true)
		check(t, "SELECT can_dm FROM app_user WHERE telegram_user_id=$1", testutil.DimaTelegram)
		worker = sender.Worker(pool)
		step(t, true)
		if len(sent) != 1 || sent[0].chat != testutil.DimaTelegram {
			t.Fatal(sent)
		}
	})
	run("threshold stays in the Mini App even with Start and a legacy job", func(t *testing.T) {
		exec(t, "UPDATE app_user SET can_dm=true")
		id := join(t, nil)
		if _, err := svc.Leave(ctx, roster.LeaveCommand{Command: cmd(), RegistrationID: id}); err != nil {
			t.Fatal(err)
		}
		join(t, nil)
		check(t, "SELECT NOT EXISTS (SELECT FROM delivery_job WHERE kind='BOOK_NOW')")
		exec(t, `INSERT INTO delivery_job(team_id,game_id,kind,dedupe_key,payload)
			SELECT team_id,game_id,kind,reason_key,jsonb_build_object('taskId',id)
			FROM captain_task WHERE kind='BOOK_NOW' AND status='OPEN'`)
		step(t, true)
		if len(sent) != 0 {
			t.Fatal(sent)
		}
		check(t, "SELECT status='SUPERSEDED' FROM delivery_job WHERE dedupe_key=$1", "book:"+game+":2")
	})
	run("same registration promoted again", func(t *testing.T) {
		join(t, nil)
		id := join(t, &roster.Addition{MemberID: member(t, "Петя")})
		expand(t, 2)
		exec(t, "UPDATE registration SET status='WAITLIST',promoted_at=NULL WHERE id=$1", id)
		exec(t, "UPDATE game SET capacity=1,version=1")
		expand(t, 2)
		for range 2 {
			step(t, true)
		}
		if len(sent) != 1 || !strings.Contains(sent[0].text, "Петя") {
			t.Fatal(sent)
		}
		check(t, "SELECT status='SUPERSEDED' FROM delivery_job WHERE dedupe_key=$1", "promoted:"+id)
		check(t, "SELECT status='SENT' FROM delivery_job WHERE dedupe_key=$1", "promoted:"+id+":2")
	})
	for name, change := range map[string]string{
		"kickoff":   "UPDATE game SET starts_at=now()",
		"cancel":    "UPDATE game SET status='CANCELLED',archived_at=now(),roster_frozen_at=now(),roster_snapshot='{}'",
		"freeze":    "UPDATE game SET roster_frozen_at=now(),roster_snapshot='{}'",
		"departure": "UPDATE registration SET status='LEFT',left_at=now()",
		"revoked":   "UPDATE team_member SET active=false",
		"declined":  "UPDATE game SET booking_status='DECLINED'",
	} {
		run("stale after prepare "+name, func(t *testing.T) {
			join(t, nil)
			join(t, &roster.Addition{MemberID: member(t, "Юля")})
			expand(t, 2)
			prepare := worker.Prepare
			worker.Prepare = func(ctx context.Context, j delivery.Job) (delivery.Request, error) {
				r, err := prepare(ctx, j)
				worker.Prepare = prepare
				exec(t, change)
				return r, err
			}
			step(t, true)
			if len(sent) != 0 {
				t.Fatal(sent)
			}
			check(t, "SELECT count(*)=1 FROM delivery_job WHERE status='SUPERSEDED' AND kind='PROMOTED'")
		})
	}
	run("late confirmation closes the threshold task without a notice", func(t *testing.T) {
		join(t, nil)
		expand(t, 2)
		join(t, &roster.Addition{MemberID: member(t, "Юля")})
		exec(t, "UPDATE game SET booking_status='CONFIRMED',confirmed_seats=1")
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { return roster.ReconcileBooking(ctx, tx, testutil.North, game) }); err != nil {
			t.Fatal(err)
		}
		check(t, "SELECT status='DONE' FROM captain_task WHERE kind='BOOK_NOW'")
		check(t, "SELECT NOT EXISTS (SELECT FROM delivery_job WHERE kind='BOOK_NOW')")
	})
	for _, kind := range []string{"LOW_ROSTER", "BOOKING_DECLINED"} {
		run(kind, func(t *testing.T) {
			join(t, nil)
			switch kind {
			case "LOW_ROSTER":
				exec(t, "UPDATE game SET capacity=2,min_to_book=2,booking_status='CONFIRMED',confirmed_seats=2")
			case "BOOKING_DECLINED":
				exec(t, "UPDATE game SET booking_status='DECLINED'")
			}
			if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { return roster.ReconcileBooking(ctx, tx, testutil.North, game) }); err != nil {
				t.Fatal(err)
			}
			step(t, true)
			if kind == "BOOKING_DECLINED" {
				// The captain has no private chat. Only the booking transition
				// queues a public notice, never this task reconciliation.
				if len(sent) != 0 {
					t.Fatal(sent)
				}
				check(t, "SELECT status='SUPERSEDED' FROM delivery_job WHERE kind=$1", kind)
				return
			}
			if len(sent) != 1 || sent[0].chat != groupID {
				t.Fatal(sent)
			}
			check(t, "SELECT status='SENT' FROM delivery_job WHERE kind=$1", kind)
		})
	}
}
