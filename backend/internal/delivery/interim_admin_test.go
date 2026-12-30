package delivery_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/LedLimon/quizzy/backend/internal/delivery"
	"github.com/LedLimon/quizzy/backend/internal/teams"
	"github.com/LedLimon/quizzy/backend/internal/testutil"
)

func (f *reminderClock) depart(user, update int64) {
	f.t.Helper()
	ctx := f.t.Context()
	for range 2 {
		if err := pgx.BeginFunc(ctx, f.pool, func(tx pgx.Tx) error {
			return teams.MembershipChange(ctx, tx, groupID, user, f.clock.Add(time.Minute).Unix(), update, false)
		}); err != nil {
			f.t.Fatal(err)
		}
	}
}

func TestInterimAdminWarnings(t *testing.T) {
	f := newReminderClock(t)
	declined := f.publish("2032-01-07T14:00:00Z", "")
	f.call("PUT", declined+"/booking", `{"expectedVersion":2,"status":"DECLINED","confirmedSeats":null}`, 200)
	// The captain is the only player. Their departure creates a new warning
	// as well as transferring the existing one on the first game.
	short := f.publish("2032-01-08T14:00:00Z", `,"minToBook":1`)
	f.call("PUT", short+"/registrations/me", "", 200)
	f.check("SELECT status='OPEN' FROM captain_task WHERE kind='BOOK_NOW'")
	f.call("PUT", short+"/booking", `{"expectedVersion":2,"status":"REQUESTED","confirmedSeats":null}`, 200)
	f.publish("2032-01-06T02:00:00Z", "")
	f.publish("2032-01-09T14:00:00Z", `,"bookingDeadlineAt":"2032-01-05T04:00:00Z"`)
	f.exec("UPDATE app_user SET can_dm=true")
	f.depart(testutil.DimaTelegram, 101)
	f.check("SELECT count(*)=4 FROM game WHERE captain_id IS NULL")
	f.check("SELECT active FROM team_member WHERE team_id=$1 AND user_id=$2", testutil.Bridges, testutil.Dima)
	f.check("SELECT count(*)=4 FROM captain_task WHERE kind='NO_CAPTAIN' AND status='OPEN'")
	f.check("SELECT count(*)=0 FROM delivery_job WHERE kind IN ('BOOK_NOW','NO_CAPTAIN')")

	text := f.tick("2032-01-05T02:00:01Z", 4)
	expectText(t, text, "в брони отказано", "в составе 0 при минимуме 1", "Проверь бронь и состав", "Заявка не подана")
	for _, post := range f.posts {
		if !strings.HasPrefix(post, "5000000005 Гера,") {
			t.Fatal(post)
		}
	}
	f.check(`SELECT count(DISTINCT c.game_id)=4 AND bool_and(j.status='SENT' AND j.attempts=1)
		FROM captain_task c JOIN delivery_job j ON j.team_id=c.team_id AND j.dedupe_key=c.reason_key
		JOIN team_member m ON m.team_id=c.team_id AND m.id=c.assignee_id
		WHERE c.status='OPEN' AND m.active AND m.role='ADMIN'`)
}

func TestInterimAdminTransferBeforeSend(t *testing.T) {
	f := newReminderClock(t)
	path := f.publish("2032-01-07T14:00:00Z", "")
	f.call("PUT", path+"/booking", `{"expectedVersion":2,"status":"DECLINED","confirmedSeats":null}`, 200)
	short := f.publish("2032-01-08T14:00:00Z", "")
	f.call("PUT", short+"/booking", `{"expectedVersion":2,"status":"REQUESTED","confirmedSeats":null}`, 200)
	f.depart(testutil.DimaTelegram, 101)
	f.exec("UPDATE app_user SET can_dm=true WHERE telegram_user_id IN (5000000005,5000000007)")
	var captain string
	if err := f.pool.QueryRow(t.Context(), "SELECT id FROM team_member WHERE team_id=$1 AND display_name='Юля'", testutil.North).Scan(&captain); err != nil {
		t.Fatal(err)
	}
	worker := f.sender.Worker(f.pool)
	worker.Kind = "BOOKING_DECLINED"
	prepare := worker.Prepare
	worker.Prepare = func(ctx context.Context, j delivery.Job) (delivery.Request, error) {
		r, err := prepare(ctx, j)
		f.request(5, "PATCH", path, `{"expectedVersion":4,"confirmedStartsAt":"2032-01-07T14:00:00Z",
			"fields":{"captainId":"`+captain+`"}}`, uuid.NewString(), 200)
		return r, err
	}
	if ok, err := worker.RunOnce(t.Context()); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if len(f.posts) != 1 || !strings.HasPrefix(f.posts[0], "5000000007 Юля,") {
		t.Fatal(f.posts)
	}

	// A refused DM must not pin the old assignee to the group retry.
	f.rejectDM = true
	worker = f.sender.Worker(f.pool)
	if ok, err := worker.RunOnce(t.Context()); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if len(f.posts) != 2 || !strings.HasPrefix(f.posts[1], "5000000005 ") {
		t.Fatal(f.posts)
	}
	f.exec("UPDATE team_member SET role='ADMIN' WHERE team_id=$1 AND display_name='Петя'", testutil.North)
	f.depart(5000000005, 102)
	text := f.tick("2032-01-05T00:02:00Z", 1)
	expectText(t, text, "-1000000000001", "tg://user?id=5000000008", "в составе 0")
	if strings.Contains(text, "5000000005") || strings.Contains(text, "Гера") {
		t.Fatal(text)
	}
	f.check("SELECT count(*)=2 AND bool_and(status='SENT') FROM delivery_job WHERE kind IN ('BOOKING_DECLINED','LOW_ROSTER')")
}

func TestInterimAdminStaleWarning(t *testing.T) {
	f := newReminderClock(t)
	for range 4 {
		path := f.publish("2032-01-07T14:00:00Z", "")
		f.call("PUT", path+"/booking", `{"expectedVersion":2,"status":"DECLINED","confirmedSeats":null}`, 200)
	}
	f.depart(testutil.DimaTelegram, 101)
	f.exec("UPDATE app_user SET can_dm=true")
	for _, change := range []func(string){
		func(id string) {
			f.exec("UPDATE captain_task SET status='DONE' WHERE game_id=$1 AND kind='BOOKING_DECLINED'", id)
		},
		func(id string) { f.exec("UPDATE game SET booking_status='REQUESTED' WHERE id=$1", id) },
		func(id string) {
			f.exec(`UPDATE captain_task SET assignee_id=(SELECT id FROM team_member WHERE team_id=$1 AND display_name='Юля')
				WHERE game_id=$2 AND kind='BOOKING_DECLINED'`, testutil.North, id)
		},
		func(string) { f.depart(5000000005, 102) },
	} {
		worker := f.sender.Worker(f.pool)
		prepare := worker.Prepare
		worker.Prepare = func(ctx context.Context, j delivery.Job) (delivery.Request, error) {
			r, err := prepare(ctx, j)
			change(*j.GameID)
			return r, err
		}
		if ok, err := worker.RunOnce(t.Context()); err != nil || !ok || len(f.posts) != 0 {
			t.Fatal(ok, err, f.posts)
		}
	}
	f.check("SELECT count(*)=4 FROM delivery_job WHERE kind='BOOKING_DECLINED' AND status='SUPERSEDED'")
	f.check("SELECT count(*)=0 FROM captain_task WHERE status='OPEN' AND assignee_id IS NOT NULL")
}
