package delivery_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/LedLimon/quizzy/backend/internal/testutil"
)

func TestBookingCatchUpMoveInsideDay(t *testing.T) {
	f := newReminderClock(t)
	ordinary := f.publish("2032-01-07T14:00:00Z", "")
	prebooked := f.publish("2032-01-07T14:00:00Z", `,"bookingStatus":"CONFIRMED","confirmedSeats":null`)
	const now = "2032-01-06T14:00:00Z"
	expectText(t, f.tick(now, 2), "Проверь бронь")

	// Moving an already warned game within the last day keeps the warning.
	for _, path := range []string{ordinary, prebooked} {
		key := uuid.NewString()
		for range 2 {
			f.request(3, "PATCH", path, `{"expectedVersion":2,"confirmedStartsAt":"2032-01-07T14:00:00Z",
				"fields":{"startsAt":"2032-01-07T12:00:00Z"}}`, key, 200)
			f.tick(now, 0)
		}
	}
	if tasks := f.call("GET", "/tasks", "", 200); strings.Count(tasks, "2032-01-07T12:00:00Z") != 2 {
		t.Fatal(tasks)
	}
	f.check(`SELECT prebooking_checked FROM game WHERE prebooked`)
	f.check(`SELECT count(*)=2 AND bool_and(status='OPEN') FROM captain_task WHERE kind='CHECK_BOOKING'`)
	f.check(`SELECT count(*)=2 FROM delivery_job WHERE kind='CHECK_BOOKING'`)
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

func TestBookingCatchUpMoves(t *testing.T) {
	for _, booking := range []string{"NOT_REQUESTED", "CONFIRMED"} {
		t.Run(booking, func(t *testing.T) {
			f := newReminderClock(t)
			now := f.clock.Format(time.RFC3339)
			start := func(hours int) string {
				return f.clock.Add(time.Duration(hours) * time.Hour).Format(time.RFC3339)
			}
			path := f.publish(start(25), `,"bookingStatus":"`+booking+`","confirmedSeats":null,
				"reminders":{"localTime":null,"dayBefore":true,"twoHoursBefore":false}`)
			f.tick(now, 0)
			move := func(version, from, to int) {
				t.Helper()
				f.call("PATCH", path, fmt.Sprintf(`{"expectedVersion":%d,"confirmedStartsAt":%q,"fields":{"startsAt":%q}}`,
					version, start(from), start(to)), 200)
			}
			move(2, 25, 23)
			expectText(t, f.tick(now, 1), "Проверь бронь")
			expectText(t, f.call("GET", "/tasks", "", 200), "CHECK_BOOKING", start(23))
			move(3, 23, 26)
			f.tick(now, 0)
			f.check(`SELECT count(*)=0 FROM captain_task WHERE status='OPEN'`)
			move(4, 26, 22)
			expectText(t, f.tick(now, 1), "Проверь бронь")
			expectText(t, f.call("GET", "/tasks", "", 200), "CHECK_BOOKING", start(22))
			f.check(`SELECT count(*)=1 FROM captain_task WHERE status='OPEN'`)
			f.check(`SELECT count(*)=2 AND bool_and(status='SENT') FROM delivery_job WHERE kind='CHECK_BOOKING'`)
			f.check(`SELECT count(*)=0 FROM delivery_job WHERE kind='REMINDER' AND status<>'SUPERSEDED'`)
			f.check(`SELECT count(*)=4 AND count(*) FILTER (WHERE status='SUPERSEDED')=2
				AND count(*) FILTER (WHERE status='SENT')=2 FROM delivery_job WHERE kind='BOOKING_CHECK'`)
			f.call("POST", path+"/cancel", `{"expectedVersion":5,"reason":null}`, 200)
			f.tick(now, 0)
			f.check(`SELECT count(*)=0 FROM captain_task WHERE status='OPEN'`)
		})
	}
}

func TestBookingCatchUpPublication(t *testing.T) {
	f := newReminderClock(t)
	const now = "2032-01-05T00:00:00Z"
	for _, tc := range []struct {
		start, fields, rule, message string
	}{
		{"2032-01-06T00:00:00Z", "", "dayBefore", "Проверь бронь"},
		{"2032-01-05T23:00:00Z", "", "dayBefore", "Проверь бронь"},
		{"2032-01-06T00:00:00Z", `,"bookingStatus":"CONFIRMED","confirmedSeats":null`, "dayBefore", "Проверь бронь"},
		{"2032-01-05T23:00:00Z", `,"bookingDeadlineAt":"2032-01-05T00:00:00Z"`, "deadline", "Срок подачи заявки наступил"},
		{"2032-01-05T23:00:00Z", `,"bookingDeadlineAt":"2032-01-05T01:00:00Z"`, "beforeDeadline", "Заявка не подана"},
		{"2032-01-05T23:00:00Z", `,"bookingDeadlineAt":"2032-01-05T02:00:00Z"`, "beforeDeadline", "Заявка не подана"},
	} {
		path := f.publish(tc.start, tc.fields+`,"reminders":{"localTime":null,"dayBefore":true,"twoHoursBefore":false}`)
		f.check(`SELECT count(*)=1 AND bool_and(payload->>'ruleId'=$2) FROM delivery_job
			WHERE kind='BOOKING_CHECK' AND status='PENDING' AND run_at<=$1`, f.clock, tc.rule)
		expectText(t, f.tick(now, 1), tc.message)
		expectText(t, f.call("GET", "/tasks", "", 200), tc.message)
		f.check(`SELECT count(*)=1 FROM captain_task WHERE status='OPEN'`)
		f.call("POST", path+"/cancel", `{"expectedVersion":2,"reason":null}`, 200)
		f.tick(now, 0)
	}
	f.check(`SELECT count(*)=0 FROM delivery_job WHERE kind='REMINDER'`)
}

func TestBookingCatchUpTemplate(t *testing.T) {
	f := newReminderClock(t)
	f.exec(`INSERT INTO quiz_template(team_id,key,organizer,series,defaults)
		VALUES ($1,'film','Клуб','Кино','{"deadlineMinutesBeforeStart":1440}')`, testutil.North)
	path := f.publishDraft(f.call("POST", "/games", `{"templateKey":"film","joinCreator":true,"fields":{
		"title":"Кино","startsAt":"2032-01-05T23:00:00Z","format":"OFFLINE","venue":"Бар","address":"Улица, 1"}}`, 201))
	const now = "2032-01-05T00:00:00Z"
	expectText(t, f.tick(now, 1), "Срок подачи заявки наступил", "В составе 1")
	expectText(t, f.call("GET", "/tasks", "", 200), "BOOKING_DEADLINE", "2032-01-04T23:00:00Z")
	f.call("PATCH", path, `{"expectedVersion":2,"confirmedStartsAt":"2032-01-05T23:00:00Z",
		"fields":{"bookingDeadlineAt":"2032-01-05T04:00:00Z"}}`, 200)
	expectText(t, f.tick(now, 1), "Проверь бронь")
	f.call("PATCH", path, `{"expectedVersion":3,"confirmedStartsAt":"2032-01-05T23:00:00Z",
		"fields":{"bookingDeadlineAt":"2032-01-05T01:00:00Z"}}`, 200)
	expectText(t, f.tick(now, 1), "Заявка не подана")
	expectText(t, f.tick("2032-01-05T01:00:00Z", 1), "Срок подачи заявки наступил")
	f.check(`SELECT count(*)=1 AND bool_and(kind='BOOKING_DEADLINE') FROM captain_task WHERE status='OPEN'`)
	f.check(`SELECT count(*)=0 FROM delivery_job WHERE kind='BOOKING_CHECK' AND status='PENDING'`)
}

func TestBookingCatchUpAcknowledged(t *testing.T) {
	f := newReminderClock(t)
	const now = "2032-01-05T00:00:00Z"
	path := f.publish("2032-01-05T23:00:00Z", "")
	f.tick(now, 1)
	var task string
	if err := f.pool.QueryRow(t.Context(), "SELECT id FROM captain_task WHERE kind='CHECK_BOOKING'").Scan(&task); err != nil {
		t.Fatal(err)
	}
	f.call("POST", "/tasks/"+task+"/resolve", `{"expectedVersion":1,"decision":"DONE"}`, 200)
	f.call("PATCH", path, `{"expectedVersion":2,"confirmedStartsAt":"2032-01-05T23:00:00Z",
		"fields":{"reminders":{"localTime":null,"dayBefore":true,"twoHoursBefore":false}}}`, 200)
	f.tick(now, 0)
	f.check(`SELECT count(*)=1 FROM delivery_job WHERE kind='BOOKING_CHECK'`)
	f.check(`SELECT count(*)=1 AND bool_and(status='DONE') FROM captain_task`)
}
