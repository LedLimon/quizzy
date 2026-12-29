package teams_test

import (
	"strings"
	"testing"

	"github.com/LedLimon/quizzy/backend/internal/teams"
	"github.com/LedLimon/quizzy/backend/internal/testutil"
)

func TestSeriesHistory(t *testing.T) {
	f := setup(t)
	add := func(team, status, series, venue string, days int) {
		t.Helper()
		f.exec(t, `INSERT INTO game(team_id, title, starts_at, ends_at, time_zone, details,
			min_to_book, capacity, organizer_limit, waitlist_enabled, booking_deadline_at, reminders,
			status, note, created_at, archived_at, roster_frozen_at, roster_snapshot)
		VALUES($1,'Игра №21','2027-01-03T16:30Z','2027-01-03T19:00Z','Europe/Moscow',
			jsonb_build_object('format','OFFLINE','organizer','Jack Quiz','series',$3::text,
				'venue',$4::text,'address','Адрес','number','21','organizerUrl','https://example.org/secret','icon','timer',
				'price','{"unit":"PER_PERSON","amountKopecks":72000,"extra":null,"sourceText":null}'::jsonb),
			3,6,9,false,'2027-01-03T14:30Z','{"localTime":"11:30","twoHoursBefore":true,"dayBefore":false}',
			$2,'секрет',now()-$5::int*interval '1 day',
			CASE WHEN $2='FINISHED' THEN now() END, CASE WHEN $2='FINISHED' THEN now() END,
			CASE WHEN $2='FINISHED' THEN '{}'::jsonb END)`, team, status, series, venue, days)
	}
	add(testutil.North, "FINISHED", "Блиц", "Первый", 4)
	add(testutil.North, "PUBLISHED", " БЛИЦ ", "Второй", 2)
	add(testutil.North, "FINISHED", "Лайт", "Первый", 3)
	add(testutil.North, "DRAFT", "Лайт", "Черновик", 1)
	add(testutil.Bridges, "PUBLISHED", "Блиц", "Чужая", 0)
	const query = "templates?includeHistory=true"
	f.dima.call(t, "GET", bridges+query, "", 403, "ROLE_REQUIRED")
	f.eva.call(t, "GET", north+query, "", 404, "NOT_FOUND")
	plain := f.dima.call(t, "GET", north+"templates", "", 200, "")
	if strings.Contains(plain, "history") || strings.Contains(plain, "venues") {
		t.Fatal(plain)
	}
	body := f.dima.call(t, "GET", north+query, "", 200, "")
	list := decode[teams.TemplateList](t, body)
	if len(list.History) != 2 || len(list.Venues) != 2 || list.History[1].Series != "Лайт" ||
		list.History[1].Venue.Name != "Первый" || strings.Contains(body, "Чужая") ||
		strings.Contains(body, "секрет") || strings.Contains(body, "secret") || strings.Contains(body, "number") {
		t.Fatal(body)
	}
	g := list.History[0]
	if g.Title != "Игра" || g.Icon == nil || *g.Icon != "timer" || g.Venue.Name != "Второй" || g.StartTime != "19:30" || *g.DurationMinutes != 150 ||
		g.Defaults.MinToBook != 3 || g.Defaults.Capacity != 6 || *g.OrganizerLimit != 9 ||
		*g.Defaults.DeadlineMinutesBeforeStart != 120 || g.Defaults.WaitlistEnabled ||
		!g.Defaults.Reminders.TwoHoursBefore || !strings.Contains(string(g.Price), "72000") {
		t.Fatal(body)
	}
}
