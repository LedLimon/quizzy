package delivery_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/LedLimon/quizzy/backend/internal/roster"
)

func TestReminderClockPrebooking(t *testing.T) {
	f := newReminderClock(t)
	f.clock = time.Date(2032, 1, 5, 14, 0, 0, 0, time.UTC)
	const fields = `,"minToBook":4,"capacity":8,"bookingStatus":"CONFIRMED","confirmedSeats":6`
	short := f.publish("2032-01-07T14:00:00Z", fields)
	full := f.publish("2032-01-07T14:00:00Z", fields)
	id := strings.TrimPrefix(short, "/games/")
	join := func(path string, user int) string {
		t.Helper()
		body := f.request(user, "PUT", path+"/registrations/me", "", uuid.NewString(), 200)
		var result roster.RosterResult
		if err := json.Unmarshal([]byte(body), &result); err != nil {
			t.Fatal(err)
		}
		return result.Registration.ID
	}
	leave := func(path string, user int, registration string) {
		t.Helper()
		f.request(user, "DELETE", path+"/registrations/me?registrationId="+registration+
			"&expectedStatus=MAIN&expectedWarnBeforeLeave=true", "", uuid.NewString(), 200)
	}
	for _, user := range []int{3, 7, 8} {
		join(full, user)
	}
	join(short, 3)
	join(short, 7)
	third := join(short, 8)
	leave(short, 11, join(short, 11))
	fourth := join(full, 11)
	f.check("SELECT count(*)=0 FROM captain_task")
	f.tick("2032-01-06T13:59:59Z", 0)
	f.clock = f.clock.Add(time.Second)
	for range 2 {
		if err := f.games.ProcessBookingChecks(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	f.check(`SELECT count(*)=1 AND bool_and(game_id=$1 AND kind='CHECK_BOOKING' AND status='OPEN'
		AND data->>'mainCount'='3' AND data->>'minimum'='4') FROM captain_task`, id)

	// Move after the check but before its notification has been sent.
	f.call("PATCH", short, `{"expectedVersion":2,"confirmedStartsAt":"2032-01-07T14:00:00Z",
		"fields":{"startsAt":"2032-01-08T14:00:00Z"}}`, 200)
	f.check("SELECT count(*)=0 FROM captain_task WHERE status='OPEN'")
	f.check(`SELECT status='SUPERSEDED' FROM delivery_job WHERE game_id=$1 AND kind='CHECK_BOOKING'`, id)
	f.check(`SELECT prebooked AND booking_status='CONFIRMED' AND confirmed_seats=6 AND
		(SELECT count(*) FROM registration WHERE game_id=$1 AND status='MAIN')=3 FROM game WHERE id=$1`, id)
	expectText(t, f.tick("2032-01-06T14:00:01Z", 1), "07.01.2032 19:00 → 08.01.2032 19:00")
	// The second game met the minimum at check time, then lost a player.
	leave(full, 11, fourth)
	expectText(t, f.tick("2032-01-06T14:01:00Z", 1), "в составе 3 при минимуме 4")
	join(full, 11)
	f.check("SELECT count(*)=0 FROM captain_task WHERE status='OPEN'")
	expectText(t, f.tick("2032-01-07T07:00:00Z", 1), "Бронь подтверждена", "id=5000000011")
	f.tick("2032-01-07T13:59:59Z", 0)
	expectText(t, f.tick("2032-01-07T14:00:00Z", 1), "Проверь бронь", "В составе 3 при минимуме 4")
	leave(short, 8, third)
	f.check(`SELECT count(*)=1 AND bool_and(kind='CHECK_BOOKING' AND data->>'mainCount'='2')
		FROM captain_task WHERE status='OPEN' AND game_id=$1`, id)
	f.tick("2032-01-07T14:00:01Z", 0)
}

func TestReminderClockLatePrebooking(t *testing.T) {
	f := newReminderClock(t)
	path := f.publish("2032-01-05T14:00:00Z", `,"bookingStatus":"CONFIRMED","confirmedSeats":null`)
	f.check("SELECT count(*)=0 FROM captain_task")
	expectText(t, f.tick("2032-01-05T00:00:01Z", 1), "В составе 0 при минимуме 4")
	f.call("PATCH", path, `{"expectedVersion":2,"confirmedStartsAt":"2032-01-05T14:00:00Z",
		"fields":{"reminders":{"localTime":null,"dayBefore":false,"twoHoursBefore":false}}}`, 200)
	f.tick("2032-01-05T00:01:00Z", 0)
	f.check("SELECT count(*)=1 FROM delivery_job WHERE kind='BOOKING_CHECK'")
	f.check("SELECT count(*)=1 FROM captain_task WHERE status='OPEN'")
}
