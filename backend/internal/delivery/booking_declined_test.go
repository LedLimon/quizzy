package delivery_test

import (
	"context"
	"io"
	"net/http"
	"path"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/LedLimon/quizzy/backend/internal/delivery"
	"github.com/LedLimon/quizzy/backend/internal/telegram"
	"github.com/LedLimon/quizzy/backend/internal/testutil"
)

type declinePin struct {
	t     *testing.T
	calls []string
}

func (p *declinePin) RoundTrip(r *http.Request) (*http.Response, error) {
	defer r.Body.Close()
	if r.PostFormValue("chat_id") != "-1000000000001" {
		p.t.Fatal("wrong publication chat", r.PostForm)
	}
	p.calls = append(p.calls, path.Base(r.URL.Path)+" "+r.PostFormValue("message_id")+" "+r.PostFormValue("rich_message"))
	body := `{"ok":true,"result":{"message_id":91,"chat":{"id":-1000000000001},"from":{"id":42,"is_bot":true}}}`
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func (p *declinePin) sync(f *reminderClock) {
	p.t.Helper()
	client := telegram.Client{BotID: 42, Membership: telegram.Membership{Token: testutil.BotToken, Transport: p}}
	sync := telegram.PinSync{Client: client, Render: f.games.RenderPin}
	for _, want := range []bool{true, false} {
		w := delivery.Worker{Pool: f.pool, Kind: "REFRESH_PIN", Prepare: sync.Prepare}
		if got, err := w.RunOnce(p.t.Context()); err != nil || got != want {
			p.t.Fatal("publication", got, err)
		}
	}
	f.check("SELECT message_id=91 AND rendered_revision=revision FROM publication WHERE team_id=$1", testutil.North)
}

func TestBookingDeclinedTeam(t *testing.T) {
	for _, tc := range []struct {
		name              string
		dm, reject, empty bool
	}{
		{"private", true, false, false},
		{"no private chat", false, false, false},
		{"private forbidden", true, true, false},
		{"no registrations", false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newReminderClock(t)
			game := f.publish("2032-01-07T14:00:00Z", `,"minToBook":1,"capacity":1`)
			if !tc.empty {
				f.request(7, "PUT", game+"/registrations/me", "", uuid.NewString(), 200)
				f.request(8, "PUT", game+"/registrations/me", "", uuid.NewString(), 200)
				f.check(`SELECT count(*) FILTER (WHERE status='MAIN')=1 AND count(*) FILTER (WHERE status='WAITLIST')=1
					FROM registration`)
			}
			f.exec(`CREATE TABLE before_decline AS SELECT id,status,queue_seq FROM registration`)
			f.exec("UPDATE app_user SET can_dm=$1", tc.dm)
			f.rejectDM = tc.reject
			pin := &declinePin{t: t}
			pin.sync(f)
			key := uuid.NewString()
			for range 2 {
				f.request(3, "PUT", game+"/booking", `{"expectedVersion":2,"status":"DECLINED","confirmedSeats":null}`, key, 200)
			}
			f.call("PUT", game+"/booking", `{"expectedVersion":3,"status":"DECLINED","confirmedSeats":null}`, 200)
			want := 1
			if tc.dm {
				want++
			}
			f.tick("2032-01-05T00:01:00Z", want)
			var group, private int
			for _, post := range f.posts {
				switch {
				case strings.HasPrefix(post, "-1000000000001 "):
					group++
					expectText(t, post, "Кино &lt;&amp;&gt;", "07.01.2032 19:00", "Площадка отказала в брони", "запись приостановлена", "Состав и резерв сохранены")
					if strings.Contains(post, "задач") || strings.Contains(post, "секрет") || strings.Contains(post, "tg://") {
						t.Fatal(post)
					}
				case strings.HasPrefix(post, "5000000003 "):
					private++
					expectText(t, post, "Проверь задачу по игре")
				default:
					t.Fatal(post)
				}
			}
			if group != 1 || private != want-1 {
				t.Fatal(f.posts)
			}
			if tc.reject {
				f.check("SELECT NOT can_dm FROM app_user WHERE telegram_user_id=$1", testutil.DimaTelegram)
			}
			pin.sync(f)
			if len(pin.calls) != 2 || !strings.HasPrefix(pin.calls[0], "sendRichMessage ") || !strings.HasPrefix(pin.calls[1], "editMessageText 91 ") {
				t.Fatal(pin.calls)
			}
			expectText(t, pin.calls[1], "В брони отказано, запись приостановлена")
			f.check(`SELECT NOT EXISTS(SELECT FROM registration r FULL JOIN before_decline b USING(id,status,queue_seq)
				WHERE r.id IS NULL OR b.id IS NULL)`)
			f.check("SELECT count(*)=1 FROM captain_task WHERE kind='BOOKING_DECLINED' AND status='OPEN'")
			f.check("SELECT NOT EXISTS(SELECT FROM delivery_job WHERE team_id=$1)", testutil.Bridges)
		})
	}
}

func TestBookingDeclinedCycle(t *testing.T) {
	f := newReminderClock(t)
	game := f.publish("2032-01-07T14:00:00Z", `,"minToBook":1`)
	f.call("PUT", game+"/registrations/me", "", 200)
	f.exec("UPDATE app_user SET can_dm=true")
	f.call("PUT", game+"/booking", `{"expectedVersion":2,"status":"DECLINED","confirmedSeats":null}`, 200)

	// Reopen after claim, before the worker binds its destination.
	w := f.sender.Worker(f.pool)
	w.Kind = "BOOKING_DECLINED_TEAM"
	prepare := w.Prepare
	w.Prepare = func(ctx context.Context, job delivery.Job) (delivery.Request, error) {
		req, err := prepare(ctx, job)
		f.call("PUT", game+"/booking", `{"expectedVersion":3,"status":"REQUESTED","confirmedSeats":null}`, 200)
		return req, err
	}
	if ok, err := w.RunOnce(t.Context()); !ok || err != nil || len(f.posts) != 0 {
		t.Fatal(ok, err, f.posts)
	}
	f.tick("2032-01-05T00:01:00Z", 0)

	// A second refusal is still pending when the next cycle also ends in a refusal.
	f.call("PUT", game+"/booking", `{"expectedVersion":4,"status":"DECLINED","confirmedSeats":null}`, 200)
	f.call("PUT", game+"/booking", `{"expectedVersion":5,"status":"REQUESTED","confirmedSeats":null}`, 200)
	f.call("PUT", game+"/booking", `{"expectedVersion":6,"status":"DECLINED","confirmedSeats":null}`, 200)
	expectText(t, f.tick("2032-01-05T00:02:00Z", 2), "-1000000000001 ", "5000000003 ")
	f.check(`SELECT count(*) FILTER (WHERE status='SUPERSEDED')=2 AND count(*) FILTER (WHERE status='SENT')=1
		FROM delivery_job WHERE kind='BOOKING_DECLINED_TEAM'`)

	f.call("PUT", game+"/booking", `{"expectedVersion":7,"status":"REQUESTED","confirmedSeats":null}`, 200)
	f.call("PUT", game+"/booking", `{"expectedVersion":8,"status":"DECLINED","confirmedSeats":null}`, 200)
	f.call("POST", game+"/cancel", `{"expectedVersion":9,"reason":"Ремонт"}`, 200)
	expectText(t, f.tick("2032-01-05T00:03:00Z", 1), "Игра отменена")
}
