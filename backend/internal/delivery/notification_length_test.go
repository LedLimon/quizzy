package delivery_test

import (
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/google/uuid"

	"github.com/LedLimon/quizzy/backend/internal/telegram"
	"github.com/LedLimon/quizzy/backend/internal/testutil"
)

type limitedBot struct {
	*reminderClock
	reject bool
	calls  int
}

func (b *limitedBot) RoundTrip(r *http.Request) (*http.Response, error) {
	b.calls++
	d := xml.NewDecoder(strings.NewReader("<message>" + r.PostFormValue("text") + "</message>"))
	size := 0
	for {
		token, err := d.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			b.t.Fatal(err)
		}
		if value, ok := token.(xml.CharData); ok {
			size += len(utf16.Encode([]rune(string(value))))
		}
	}
	if size > 4096 {
		b.t.Errorf("notification has %d UTF-16 units after parsing HTML", size)
	}
	if b.reject || size > 4096 {
		return &http.Response{StatusCode: 400, Body: io.NopCloser(strings.NewReader(
			`{"ok":false,"error_code":400,"description":"Bad Request: message is too long"}`))}, nil
	}
	return b.reminderClock.RoundTrip(r)
}

func TestLongGameNotifications(t *testing.T) {
	f := newReminderClock(t)
	bot := &limitedBot{reminderClock: f}
	client := telegram.Client{BotID: 42, Membership: telegram.Membership{Token: testutil.BotToken, Transport: bot}}
	f.sender.Send = client.SendNotification
	path := f.publish("2032-01-07T14:00:00Z", `,"capacity":18`)
	reg := path + "/registrations"
	f.call("PUT", reg+"/me", "", 200)
	for i := range 17 {
		f.call("POST", reg, fmt.Sprintf(`{"guestName":"%s%02d"}`, strings.Repeat("Я", 250), i), 200)
	}
	f.request(7, "PUT", reg+"/me", "", uuid.NewString(), 200)
	f.call("POST", reg, `{"guestName":"Гость <&> @stranger 🎉"}`, 200)
	f.call("POST", path+"/reminders", "", 202)
	reminder := f.tick("2032-01-05T00:01:00Z", 1)
	expectText(t, reminder, "07.01.2032 19:00", "Ждём подтверждение", "Свободных мест: 0", "id=5000000003")
	if strings.Contains(reminder, "Резерв") || strings.Count(reminder, "tg://user") != 1 || strings.Count(reminder, "легионер") != 17 {
		t.Fatal(reminder)
	}
	for i := range 17 {
		expectText(t, reminder, fmt.Sprintf("%02d · легионер", i))
	}
	f.call("PATCH", path, `{"expectedVersion":2,"confirmedStartsAt":"2032-01-07T14:00:00Z",
		"fields":{"startsAt":"2032-01-08T15:00:00Z","address":"`+strings.Repeat("Дом 🎉<&> ", 24)+`"}}`, 200)
	changed := f.tick("2032-01-05T00:02:00Z", 1)
	expectText(t, changed, "07.01.2032 19:00 → 08.01.2032 20:00", "Адрес: Улица, 1 → Дом 🎉&lt;&amp;&gt;")
	f.call("POST", path+"/cancel", `{"expectedVersion":3,"reason":"Ремонт <зала>"}`, 200)
	cancelled := f.tick("2032-01-05T00:03:00Z", 1)
	expectText(t, cancelled, "Игра отменена", "08.01.2032 20:00", "Ремонт &lt;зала&gt;")
	for _, post := range []string{changed, cancelled} {
		expectText(t, post, "id=5000000003", `Резерв: <a href="tg://user?id=5000000007">`, "Гость &lt;&amp;&gt; @\u200bstranger 🎉", "?startapp=north")
		if strings.Count(post, "tg://user") != 2 || strings.Count(post, "легионер") != 18 {
			t.Fatal(post)
		}
	}
	f.tick("2032-01-05T01:00:00Z", 0)
	if bot.calls != 3 {
		t.Fatal(bot.calls)
	}
}

func TestNotificationLengthFailures(t *testing.T) {
	f := newReminderClock(t)
	bot := &limitedBot{reminderClock: f, reject: true}
	client := telegram.Client{BotID: 42, Membership: telegram.Membership{Token: testutil.BotToken, Transport: bot}}
	f.sender.Send = client.SendNotification
	path := f.publish("2032-01-07T14:00:00Z", "")
	f.call("PUT", path+"/registrations/me", "", 200)
	f.call("POST", path+"/reminders", "", 202)
	f.tick("2032-01-05T00:01:00Z", 0)
	bot.reject = false
	f.tick("2032-01-05T01:00:00Z", 0)
	f.check(`SELECT count(*)=1 FROM delivery_job WHERE kind='REMINDER' AND status='FAILED'
		AND attempts=1 AND last_error LIKE '%too long%'`)

	// Even one character per guest plus separators cannot fit the frozen queue.
	f.exec(`INSERT INTO registration(team_id,game_id,guest_name,added_by,status,queue_seq)
		SELECT team_id,game_id,'Гость '||i,added_by,'WAITLIST',i
		FROM registration CROSS JOIN generate_series(2,2500) i WHERE status='MAIN'`)
	f.call("POST", path+"/cancel", `{"expectedVersion":2,"reason":"Ремонт"}`, 200)
	f.tick("2032-01-05T02:00:00Z", 0)
	f.tick("2032-01-05T03:00:00Z", 0)
	f.check(`SELECT status='FAILED' AND attempts=1 AND last_error LIKE '%too long%' AND lease_until IS NULL
		FROM delivery_job WHERE kind='GAME_CANCELLED'`)
	if bot.calls != 1 {
		t.Fatalf("got %d requests, want only the initial rejection", bot.calls)
	}
}
