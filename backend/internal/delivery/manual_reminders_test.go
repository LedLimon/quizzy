package delivery_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/LedLimon/quizzy/backend/internal/delivery"
)

func TestManualReminderSurvivesEdits(t *testing.T) {
	f := newReminderClock(t)
	const start, moved = "2032-01-07T14:00:00Z", "2032-01-08T15:00:00Z"
	path := f.publish(start, `,"minToBook":2,"capacity":2`)
	f.call("PUT", path+"/booking", `{"expectedVersion":2,"status":"CONFIRMED","confirmedSeats":null}`, 200)
	f.call("PUT", path+"/registrations/me", "", 200)
	key := uuid.NewString()
	request := func() string { return f.request(3, "POST", path+"/reminders", "", key, 202) }
	accepted := request()
	var id, dedupe string
	check := func(want string) {
		t.Helper()
		var count int
		var jobID, key, status string
		err := f.pool.QueryRow(t.Context(), `SELECT count(*) OVER (),id,dedupe_key,status
			FROM delivery_job WHERE kind='REMINDER' AND payload->>'ruleId' LIKE 'manual:%'`).
			Scan(&count, &jobID, &key, &status)
		if err != nil || count != 1 || status != want {
			t.Fatalf("got %d manual reminders, status %s, want one %s: %v", count, status, want, err)
		}
		if id != "" && (jobID != id || key != dedupe) {
			t.Fatal("manual command was replaced")
		}
		id, dedupe = jobID, key
	}
	check("PENDING")
	edit := func(version int, at, fields string) {
		t.Helper()
		f.call("PATCH", path, fmt.Sprintf(`{"expectedVersion":%d,"confirmedStartsAt":%q,"fields":%s}`, version, at, fields), 200)
		check("PENDING")
	}
	edit(3, start, `{"price":{"unit":"PER_TEAM","amountKopecks":210050,"extra":null,"sourceText":null}}`)
	edit(4, start, `{"address":"Улица, 2"}`)
	edit(5, start, `{"startsAt":"`+moved+`"}`)
	edit(6, moved, `{"reminders":{"localTime":"12:30","twoHoursBefore":false,"dayBefore":false}}`)
	f.clock = f.clock.Add(time.Minute)
	if request() != accepted {
		t.Fatal("replay changed acceptance time")
	}
	for _, user := range []int{7, 8} {
		f.request(user, "PUT", path+"/registrations/me", "", uuid.NewString(), 200)
	}
	posts := f.tick("2032-01-05T00:02:00Z", 2)
	expectText(t, posts, "Изменения в игре", "Бронь подтверждена")
	check("SENT")
	for _, post := range f.posts {
		expectText(t, post, "08.01.2032 20:00", "Улица, 2", "2100,50 ₽", "id=5000000007")
		if strings.Contains(post, "Изменения в игре") {
			expectText(t, post, "Резерв:", "id=5000000008")
		} else {
			expectText(t, post, "Бронь подтверждена", "Свободных мест: 0")
			if strings.Contains(post, "id=5000000008") || strings.Contains(post, "Улица, 1") {
				t.Fatal(post)
			}
		}
	}
	expectText(t, f.tick("2032-01-08T07:30:00Z", 1), "Бронь подтверждена")
	f.check(`SELECT count(*)=1 FROM delivery_job WHERE kind='REMINDER' AND status='SENT' AND payload->>'ruleId'='localTime'`)
}

func TestManualReminderSendBoundary(t *testing.T) {
	f := newReminderClock(t)
	path := f.publish("2032-01-07T14:00:00Z", "")
	f.call("PUT", path+"/registrations/me", "", 200)
	key := uuid.NewString()
	request := func() string { return f.request(3, "POST", path+"/reminders", "", key, 202) }
	accepted := request()
	edit := func(version int, address string) {
		t.Helper()
		f.call("PATCH", path, fmt.Sprintf(`{"expectedVersion":%d,"confirmedStartsAt":"2032-01-07T14:00:00Z",
			"fields":{"address":%q}}`, version, address), 200)
	}
	check := func(status string) {
		t.Helper()
		f.check(`SELECT count(*)=1 AND bool_and(status=$1 AND attempts=1) FROM delivery_job
			WHERE kind='REMINDER' AND payload->>'ruleId' LIKE 'manual:%'`, status)
	}

	// Interleave real edits after claim and after the send transaction commits.
	sender := f.sender
	sender.Send = func(ctx context.Context, chatID int64, text string) (int64, error) {
		expectText(t, text, "Улица, 2", "id=5000000007")
		edit(3, "Улица, 3")
		check("SENDING")
		if _, err := f.sender.Send(ctx, chatID, text); err != nil {
			t.Fatal(err)
		}
		return 0, context.DeadlineExceeded // Telegram may already have posted it.
	}
	worker := sender.Worker(f.pool)
	prepare := worker.Prepare
	worker.Prepare = func(ctx context.Context, j delivery.Job) (delivery.Request, error) {
		req, err := prepare(ctx, j)
		edit(2, "Улица, 2")
		f.request(7, "PUT", path+"/registrations/me", "", uuid.NewString(), 200)
		check("LEASED")
		return req, err
	}
	if got, err := worker.RunOnce(t.Context()); err != nil || !got || len(f.posts) != 1 {
		t.Fatal(got, err, f.posts)
	}
	check("UNKNOWN")
	edit(4, "Улица, 4")
	if request() != accepted {
		t.Fatal("replay changed response")
	}
	expectText(t, f.tick("2032-01-05T00:01:00Z", 1), "Изменения в игре", "Улица, 1 → Улица, 4")
	check("UNKNOWN")
}

func TestManualReminderUnavailableAfterEdit(t *testing.T) {
	f := newReminderClock(t)
	queue := func() string {
		t.Helper()
		path := f.publish("2032-01-05T05:30:00Z", "")
		f.call("PUT", path+"/registrations/me", "", 200)
		f.call("POST", path+"/reminders", "", 202)
		f.call("PATCH", path, `{"expectedVersion":2,"confirmedStartsAt":"2032-01-05T05:30:00Z",
			"fields":{"venue":"Зал"}}`, 200)
		return path
	}
	f.call("POST", queue()+"/cancel", `{"expectedVersion":3,"reason":null}`, 200)
	f.check(`SELECT status='SUPERSEDED' FROM delivery_job WHERE kind='REMINDER' AND payload->>'ruleId' LIKE 'manual:%'`)
	f.call("PUT", queue()+"/booking", `{"expectedVersion":3,"status":"DECLINED","confirmedSeats":null}`, 200)
	worker := f.sender.Worker(f.pool)
	worker.Kind = "REMINDER"
	if _, err := worker.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	queue()
	f.clock = f.clock.Add(5*time.Hour + 30*time.Minute) // Before the lifecycle worker freezes the roster.
	if _, err := worker.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.check(`SELECT count(*)=3 AND bool_and(status='SUPERSEDED') FROM delivery_job
		WHERE kind='REMINDER' AND payload->>'ruleId' LIKE 'manual:%'`)
	if len(f.posts) != 0 {
		t.Fatal(f.posts)
	}
}
