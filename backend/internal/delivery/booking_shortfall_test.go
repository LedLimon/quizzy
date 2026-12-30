package delivery_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/LedLimon/quizzy/backend/internal/booking"
	"github.com/LedLimon/quizzy/backend/internal/games"
	"github.com/LedLimon/quizzy/backend/internal/roster"
)

const (
	shortfallStart = "2032-01-07T14:00:00Z"
	shortfallCheck = "2032-01-06T14:00:00Z"
)

func (f *reminderClock) warning(path, kind string) booking.Task {
	f.t.Helper()
	var tasks struct{ Items []booking.Task }
	if err := json.Unmarshal([]byte(f.call("GET", "/tasks", "", 200)), &tasks); err != nil {
		f.t.Fatal(err)
	}
	if kind == "" && len(tasks.Items) == 0 {
		return booking.Task{}
	}
	if len(tasks.Items) != 1 || tasks.Items[0].Kind != kind || tasks.Items[0].Status != "OPEN" ||
		tasks.Items[0].GameID == nil || *tasks.Items[0].GameID != strings.TrimPrefix(path, "/games/") {
		f.t.Fatalf("want only %q, got %+v", kind, tasks.Items)
	}
	return tasks.Items[0]
}

func TestBookingShortfallAfterPublication(t *testing.T) {
	f := newReminderClock(t)
	f.clock = f.clock.Add(14 * time.Hour)
	path := f.publish(shortfallStart, `,"minToBook":4`)
	f.call("PUT", path+"/booking", `{"expectedVersion":2,"status":"CONFIRMED","confirmedSeats":null}`, 200)
	first := f.warning(path, "LOW_ROSTER")
	expectText(t, f.tick("2032-01-05T14:00:00Z", 1), "в составе 0 при минимуме 4")
	f.tick(shortfallCheck, 0)
	current := f.warning(path, "LOW_ROSTER")
	if current.ID != first.ID || current.Version != first.Version+1 || current.Urgent ||
		current.DueAt == nil || current.DueAt.UTC().Format(time.RFC3339) != shortfallStart ||
		current.AssigneeID == nil || first.AssigneeID == nil || *current.AssigneeID != *first.AssigneeID {
		t.Fatalf("day-before check: %+v -> %+v", first, current)
	}
	expectText(t, current.Message, "В составе 0 при минимуме 4")
	f.check("SELECT count(*)=1 FROM delivery_job WHERE kind IN ('LOW_ROSTER','CHECK_BOOKING')")
}

func (f *reminderClock) joinMain(path string, user int) string {
	f.t.Helper()
	var result roster.RosterResult
	body := f.request(user, "PUT", path+"/registrations/me", "", uuid.NewString(), 200)
	if err := json.Unmarshal([]byte(body), &result); err != nil || result.Registration == nil || result.Registration.Status != "MAIN" {
		f.t.Fatal(body, err)
	}
	return result.Registration.ID
}

func TestBookingShortfallAcknowledged(t *testing.T) {
	f := newReminderClock(t)
	path := f.publish(shortfallStart, "")
	f.call("PUT", path+"/booking", `{"expectedVersion":2,"status":"REQUESTED","confirmedSeats":null}`, 200)
	task := f.warning(path, "LOW_ROSTER")
	f.call("POST", "/tasks/"+task.ID+"/resolve", `{"expectedVersion":1,"decision":"DISMISS"}`, 200)
	f.check("SELECT status='SUPERSEDED' FROM delivery_job WHERE kind='LOW_ROSTER'")
	f.joinMain(path, 7)
	f.tick(shortfallCheck, 0)
	f.warning(path, "")
	f.check("SELECT count(*)=1 AND bool_and(status='DISMISSED') FROM captain_task")
}

func TestBookingShortfallEscalation(t *testing.T) {
	f := newReminderClock(t)
	path := f.publish(shortfallStart, `,"bookingDeadlineAt":"2032-01-06T17:00:00Z"`)
	process := func(hour int) {
		t.Helper()
		f.clock = time.Date(2032, 1, 6, hour, 0, 0, 0, time.UTC)
		if err := f.games.ProcessBookingChecks(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	process(14)
	first := f.warning(path, "CHECK_BOOKING")
	f.exec("UPDATE delivery_job SET status='LEASED',lease_until=now()+interval '1 minute' WHERE kind='CHECK_BOOKING'")
	process(15)
	urgent := f.warning(path, "BOOKING_DEADLINE")
	if urgent.ID != first.ID || urgent.Version != first.Version+1 || !urgent.Urgent || urgent.DueAt == nil || urgent.DueAt.UTC().Hour() != 17 {
		t.Fatalf("escalation: %+v -> %+v", first, urgent)
	}
	f.check("SELECT status='SUPERSEDED' AND lease_until IS NULL FROM delivery_job WHERE kind='CHECK_BOOKING'")
	f.joinMain(path, 7)
	process(17)
	expired := f.warning(path, "BOOKING_DEADLINE")
	if expired.ID != first.ID || expired.Version != urgent.Version+2 || !expired.Urgent {
		t.Fatalf("deadline: %+v", expired)
	}
	expectText(t, expired.Message, "Срок подачи заявки наступил", "1 при минимуме 4")
	f.check("SELECT count(*)=1 FROM delivery_job WHERE kind='BOOKING_DEADLINE' AND status='SUPERSEDED'")
	f.call("PUT", path+"/booking", `{"expectedVersion":2,"status":"REQUESTED","confirmedSeats":null}`, 200)
	low := f.warning(path, "LOW_ROSTER")
	if low.ID != first.ID || low.Version != expired.Version+1 || low.Urgent {
		t.Fatalf("changed reason: %+v", low)
	}
	f.check("SELECT count(*)=2 AND bool_and(status='SUPERSEDED') FROM delivery_job WHERE kind='BOOKING_DEADLINE'")
	expectText(t, f.tick("2032-01-06T17:01:00Z", 1), "в составе 1 при минимуме 4")
}

func TestBookingShortfallConcurrentCheck(t *testing.T) {
	f := newReminderClock(t)
	path := f.publish(shortfallStart, "")
	f.call("PUT", path+"/booking", `{"expectedVersion":2,"status":"CONFIRMED","confirmedSeats":3,"acceptBelowMinimum":true}`, 200)
	first := f.warning(path, "LOW_ROSTER")
	var captain string
	if err := f.pool.QueryRow(t.Context(), "SELECT id FROM team_member WHERE display_name='Юля' AND team_id=$1", first.TeamID).Scan(&captain); err != nil {
		t.Fatal(err)
	}
	f.call("PATCH", path, `{"expectedVersion":3,"confirmedStartsAt":"`+shortfallStart+`","fields":{"captainId":"`+captain+`"}}`, 200)
	f.clock = f.clock.Add(38 * time.Hour)
	restarted := games.Service{Pool: f.pool, Access: f.games.Access}
	done := make(chan error, 2)
	for _, service := range []games.Service{f.games, restarted} {
		go func() { done <- service.ProcessBookingChecks(t.Context()) }()
	}
	f.joinMain(path, 8)
	for range 2 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	expectText(t, f.tick(shortfallCheck, 1), "5000000007", "в составе 1 при минимуме 3")
	task := f.warning(path, "LOW_ROSTER")
	if task.ID != first.ID || task.AssigneeID == nil || *task.AssigneeID != captain || task.Version != first.Version+3 {
		t.Fatalf("concurrent update: %+v -> %+v", first, task)
	}
	expectText(t, task.Message, "В составе 1 при минимуме 3")
	f.exec("UPDATE delivery_job SET status='PENDING' WHERE kind='BOOKING_CHECK'")
	f.tick(shortfallCheck, 0)
	if replay := f.warning(path, "LOW_ROSTER"); replay.ID != task.ID || replay.Version != task.Version {
		t.Fatalf("replayed check: %+v", replay)
	}
	f.joinMain(path, 3)
	f.joinMain(path, 7)
	f.warning(path, "")
}

func (f *reminderClock) leaveMain(path string, user int, id string, confirmed bool) {
	f.t.Helper()
	f.request(user, "DELETE", fmt.Sprintf("%s/registrations/me?registrationId=%s&expectedStatus=MAIN&expectedWarnBeforeLeave=%t",
		path, id, confirmed), "", uuid.NewString(), 200)
}

func TestBookingShortfallCycles(t *testing.T) {
	for _, tc := range []struct {
		name, status, seats string
		prebooked           bool
	}{
		{"confirmed", "CONFIRMED", "null", false},
		{"requested", "REQUESTED", "null", false},
		{"partial", "CONFIRMED", "4", false},
		{"prebooked", "CONFIRMED", "4", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newReminderClock(t)
			fields := `,"minToBook":4,"capacity":8`
			if tc.prebooked {
				fields += `,"bookingStatus":"CONFIRMED","confirmedSeats":4`
			}
			path := f.publish(shortfallStart, fields)
			for _, user := range []int{3, 7, 8} {
				f.joinMain(path, user)
			}
			fourth := f.joinMain(path, 11)
			if !tc.prebooked {
				f.warning(path, "BOOK_NOW")
				f.call("PUT", path+"/booking", fmt.Sprintf(`{"expectedVersion":2,"status":%q,"confirmedSeats":%s}`, tc.status, tc.seats), 200)
			}
			if tc.seats == "4" {
				expectText(t, f.request(12, "PUT", path+"/registrations/me", "", uuid.NewString(), 200), "WAITLIST")
				f.leaveMain(path, 11, fourth, true)
				f.warning(path, "")
				f.check("SELECT count(*)=0 FROM captain_task WHERE kind='LOW_ROSTER'")
				expectText(t, f.tick("2032-01-05T01:00:00Z", 1), "освободилось место")
			}
			var id string
			if err := f.pool.QueryRow(t.Context(), "SELECT id FROM registration WHERE status='MAIN' ORDER BY queue_seq DESC LIMIT 1").Scan(&id); err != nil {
				t.Fatal(err)
			}
			user := 11
			if tc.seats == "4" {
				user = 12
			}
			f.leaveMain(path, user, id, tc.status == "CONFIRMED")
			kind := "LOW_ROSTER"
			var first booking.Task
			if tc.prebooked {
				f.warning(path, "")
				kind = "CHECK_BOOKING"
			} else {
				first = f.warning(path, kind)
			}
			expectText(t, f.tick(shortfallCheck, 1), "3 при минимуме 4", "5000000003")
			current := f.warning(path, kind)
			if !tc.prebooked && (current.ID != first.ID || current.Version != first.Version+1) {
				t.Fatalf("replaced warning: %+v -> %+v", first, current)
			}
			fourth = f.joinMain(path, 11)
			f.warning(path, "")
			f.leaveMain(path, 11, fourth, tc.status == "CONFIRMED")
			again := f.warning(path, "LOW_ROSTER")
			if again.ID == current.ID || again.Version != 1 {
				t.Fatalf("reused resolved warning: %+v", again)
			}
			expectText(t, f.tick("2032-01-06T14:01:00Z", 1), "в составе 3 при минимуме 4")
			f.joinMain(path, 11)
			f.warning(path, "")
		})
	}
}
