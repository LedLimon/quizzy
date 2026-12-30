package delivery_test

import (
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestBookingCatchUpMoveInsideDay(t *testing.T) {
	f := newReminderClock(t)
	path := f.publish("2032-01-07T14:00:00Z", "")
	const now = "2032-01-06T14:00:00Z"
	expectText(t, f.tick(now, 1), "Проверь бронь")

	// Moving an already warned game within the last day keeps the warning.
	key := uuid.NewString()
	for range 2 {
		f.request(3, "PATCH", path, `{"expectedVersion":2,"confirmedStartsAt":"2032-01-07T14:00:00Z",
			"fields":{"startsAt":"2032-01-07T12:00:00Z"}}`, key, 200)
		f.tick(now, 0)
		expectText(t, f.call("GET", "/tasks", "", 200), "CHECK_BOOKING", "2032-01-07T12:00:00Z")
	}
	f.check(`SELECT count(*)=1 FROM captain_task WHERE status='OPEN'`)
	f.check(`SELECT count(*)=1 FROM delivery_job WHERE kind='CHECK_BOOKING'`)
}

func TestBookingCatchUpDeadline(t *testing.T) {
	f := newReminderClock(t)
	path := f.publish("2032-01-07T14:00:00Z", `,"bookingDeadlineAt":"2032-01-04T20:00:00Z"`)
	// The lineup can change between publication and the worker's first pass.
	f.call("PUT", path+"/registrations/me", "", 200)
	expectText(t, f.tick("2032-01-05T00:00:00Z", 1), "Срок подачи заявки наступил", "В составе 1 при минимуме 4")
	f.tick("2032-01-06T14:01:00Z", 0)
	expectText(t, f.call("GET", "/tasks", "", 200), "BOOKING_DEADLINE", `"urgent":true`, "В составе 1 при минимуме 4")
	f.check(`SELECT count(*)=1 AND bool_and(data->>'ruleId'='deadline') FROM captain_task WHERE status='OPEN'`)
	f.check(`SELECT count(*)=1 FROM delivery_job WHERE kind='BOOKING_DEADLINE'`)
	f.call("PUT", path+"/booking", `{"expectedVersion":2,"status":"REQUESTED","confirmedSeats":null}`, 200)
	expectText(t, f.tick("2032-01-06T14:02:00Z", 1), "Проверь число мест")
	if tasks := f.call("GET", "/tasks", "", 200); strings.Contains(tasks, "BOOKING_DEADLINE") {
		t.Fatal(tasks)
	}
}
