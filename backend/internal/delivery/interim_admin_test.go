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

// Change state after claiming the job, before the transaction that binds
// the recipient and commits SENDING.
func (f *reminderClock) sendDeclinedAfter(change func(gameID string)) {
	f.t.Helper()
	worker := f.sender.Worker(f.pool)
	worker.Kind = "BOOKING_DECLINED"
	prepare := worker.Prepare
	worker.Prepare = func(ctx context.Context, j delivery.Job) (delivery.Request, error) {
		r, err := prepare(ctx, j)
		if err == nil {
			change(*j.GameID)
		}
		return r, err
	}
	if ok, err := worker.RunOnce(f.t.Context()); err != nil || !ok {
		f.t.Fatal(ok, err)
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

	text := f.tick("2032-01-05T02:00:01Z", 5)
	expectText(t, text, "в брони отказано", "в составе 0 при минимуме 1", "Проверь бронь и состав", "Заявка не подана", "Площадка отказала в брони")
	for _, post := range f.posts {
		if strings.HasPrefix(post, "-1000000000001 ") {
			expectText(t, post, "Площадка отказала в брони")
			continue
		}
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
	f.sendDeclinedAfter(func(string) {
		f.request(5, "PATCH", path, `{"expectedVersion":4,"confirmedStartsAt":"2032-01-07T14:00:00Z",
			"fields":{"captainId":"`+captain+`"}}`, uuid.NewString(), 200)
	})
	if len(f.posts) != 1 || !strings.HasPrefix(f.posts[0], "5000000007 Юля,") {
		t.Fatal(f.posts)
	}

	// A refused DM must not pin the old assignee to the group retry.
	f.rejectDM = true
	worker := f.sender.Worker(f.pool)
	worker.Kind = "LOW_ROSTER"
	if ok, err := worker.RunOnce(t.Context()); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if len(f.posts) != 2 || !strings.HasPrefix(f.posts[1], "5000000005 ") {
		t.Fatal(f.posts)
	}
	f.exec("UPDATE team_member SET role='ADMIN' WHERE team_id=$1 AND display_name='Петя'", testutil.North)
	f.depart(5000000005, 102)
	text := f.tick("2032-01-05T00:02:00Z", 2)
	expectText(t, text, "-1000000000001", "tg://user?id=5000000008", "в составе 0", "Площадка отказала в брони")
	if strings.Contains(text, "5000000005") || strings.Contains(text, "Гера") {
		t.Fatal(text)
	}
	f.check("SELECT count(*)=2 AND bool_and(status='SENT') FROM delivery_job WHERE kind IN ('BOOKING_DECLINED','LOW_ROSTER')")
}

func TestInterimAdminStaleWarning(t *testing.T) {
	f := newReminderClock(t)
	changes := []struct {
		name  string
		apply func(string)
	}{
		{"closed task", func(id string) {
			f.exec("UPDATE captain_task SET status='DONE' WHERE game_id=$1 AND kind='BOOKING_DECLINED'", id)
		}},
		{"booking changed", func(id string) {
			f.exec("UPDATE game SET booking_status='REQUESTED' WHERE id=$1", id)
		}},
		{"admin only in another team", func(string) {
			f.exec("UPDATE team_member SET role='PLAYER' WHERE team_id=$1 AND role='ADMIN'", testutil.North)
		}},
		{"inactive admin", func(string) {
			f.exec("UPDATE team_member SET active=false WHERE team_id=$1 AND role='ADMIN'", testutil.North)
		}},
		{"last admin left", func(string) { f.depart(5000000005, 102) }},
	}
	for range changes {
		path := f.publish("2032-01-07T14:00:00Z", "")
		f.call("PUT", path+"/booking", `{"expectedVersion":2,"status":"DECLINED","confirmedSeats":null}`, 200)
	}
	f.depart(testutil.DimaTelegram, 101)
	f.exec("UPDATE app_user SET can_dm=true")
	f.exec(`INSERT INTO team_member(team_id,user_id,display_name,role,verified_at)
		SELECT $1,user_id,display_name,'ADMIN',now() FROM team_member WHERE team_id=$2 AND role='ADMIN'`,
		testutil.Bridges, testutil.North)
	for _, change := range changes {
		f.exec("UPDATE team_member SET active=true,role='ADMIN' WHERE team_id=$1 AND display_name='Гера'", testutil.North)
		f.sendDeclinedAfter(change.apply)
		if len(f.posts) != 0 {
			t.Fatal(change.name, f.posts)
		}
	}
	f.check("SELECT count(*)=$1 FROM delivery_job WHERE kind='BOOKING_DECLINED' AND status='SUPERSEDED'", len(changes))
	f.check("SELECT count(*)=0 FROM captain_task WHERE status='OPEN' AND assignee_id IS NOT NULL")
	f.check("SELECT active AND role='ADMIN' FROM team_member WHERE team_id=$1 AND display_name='Гера'", testutil.Bridges)
}
