package games_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/LedLimon/quizzy/backend/internal/catalog"
	"github.com/LedLimon/quizzy/backend/internal/games"
	"github.com/LedLimon/quizzy/backend/internal/testutil"
	"github.com/LedLimon/quizzy/backend/internal/testutil/catalogweek"
)

func TestPrebooking(t *testing.T) {
	s := setupGames(t)
	ctx := t.Context()
	body := strings.Replace(draftBody, `"organizerLimit":6`, `"capacity":8,"minToBook":4,"bookingStatus":"CONFIRMED","confirmedSeats":6`, 1)
	d := createGame(t, s, command(body))
	id := d.Game.ID
	reopened, err := s.GetManagedGame(ctx, testutil.North, id, s.dima)
	if err != nil || reopened.Game.BookingStatus != "CONFIRMED" || reopened.Game.Roster.Capacity != 6 ||
		reopened.Management.Capacity != 8 || reopened.Game.MinToBook != 4 || !reopened.Management.Prebooked ||
		reopened.Game.ConfirmedSeats == nil || *reopened.Game.ConfirmedSeats != 6 ||
		reopened.Management.BookingUpdatedBy == nil || reopened.Management.BookingUpdatedAt == nil {
		t.Fatalf("reopened draft: %+v, %v", reopened, err)
	}
	p := preview(t, s, id)
	if !strings.Contains(p.PinText, "Бронь подтверждена") || !strings.Contains(p.PinText, "0/6") {
		t.Fatal(p.PinText)
	}
	pub := publish(t, s, confirm(p, id))
	s.MiniAppURL = "https://t.me/quizzy_bot/quiz"
	pin, err := s.RenderPin(ctx, testutil.North, &pub.ID)
	if err != nil || pin.PreviewText != p.PinText {
		t.Fatalf("first message: %s, %v", pin.PreviewText, err)
	}
}

func TestCatalogPrebooking(t *testing.T) {
	s := setupGames(t)
	ctx := t.Context()
	week := catalogweek.New(now)
	week.Import(t, s.Pool, "initial")
	list, err := s.ListCatalog(ctx, testutil.North, s.dima, catalog.Filters{})
	if err != nil || len(list.Items) == 0 {
		t.Fatalf("catalog: %v", err)
	}
	item := list.Items[0]
	d := createGame(t, s, command(fmt.Sprintf(`{"catalogEventId":%q,"catalogVersion":%d,"joinCreator":true,
		"fields":{"capacity":8,"bookingStatus":"CONFIRMED","confirmedSeats":null}}`, item.ID, item.Version)))
	if !d.Management.Prebooked || d.Game.ConfirmedSeats != nil || d.Game.Roster.Capacity != 8 {
		t.Fatalf("whole team: %+v", d)
	}
	id := d.Game.ID
	_, err = s.EditGame(ctx, testutil.North, id, s.dima, command(`{"expectedVersion":1,
		"fields":{"venue":"Наш зал","confirmedSeats":6}}`))
	if err != nil {
		t.Fatal(err)
	}
	batch := `"drafts":[{"gameId":"` + id + `","expectedVersion":2}]`
	p, err := s.Preview(ctx, testutil.North, s.dima, command("{"+batch+"}"))
	if err != nil || !strings.Contains(p.PinText, "Бронь подтверждена\nСостав 1/6") {
		t.Fatalf("catalog preview: %s, %v", p.PinText, err)
	}
	publish(t, s, command("{"+batch+`,"expectedPreviewVersion":"`+p.PreviewVersion+`"}`))
	week.Import(t, s.Pool, "move")
	tasks, err := s.ListTasks(ctx, testutil.North, s.dima)
	if err != nil || len(tasks) != 1 || tasks[0].Kind != "SOURCE_CHANGED" {
		t.Fatalf("catalog tasks: %+v, %v", tasks, err)
	}
	_, err = s.ResolveTask(ctx, testutil.North, tasks[0].ID, s.dima, command(fmt.Sprintf(
		`{"expectedVersion":%d,"decision":"ACCEPT_SOURCE"}`, tasks[0].Version)))
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.GetManagedGame(ctx, testutil.North, id, s.dima)
	if err != nil || !got.Management.Prebooked || got.Management.Capacity != 8 || got.Game.Roster.Capacity != 6 ||
		got.Game.BookingStatus != "CONFIRMED" || *got.Game.Conditions.Venue != "Наш зал" ||
		got.Game.Conditions.StartsAt.Equal(d.Game.Conditions.StartsAt) {
		t.Fatalf("catalog update: %+v, %v", got, err)
	}
}

func TestDraftBookingValidation(t *testing.T) {
	s := setupGames(t)
	ctx := t.Context()
	limited := createGame(t, s, command(strings.Replace(draftBody, `"organizerLimit":6`,
		`"organizerLimit":3,"bookingStatus":"CONFIRMED","confirmedSeats":3`, 1)))
	if limited.Game.MinToBook != 3 || limited.Game.Roster.Capacity != 3 {
		t.Fatalf("inherited minimum: %+v", limited.Game)
	}
	id := createGame(t, s, command(draftBody)).Game.ID
	edit := func(version int, fields string) (games.Detail, error) {
		return s.EditGame(ctx, testutil.North, id, s.dima, command(fmt.Sprintf(
			`{"expectedVersion":%d,"fields":{%s}}`, version, fields)))
	}
	for _, fields := range []string{
		`"bookingStatus":"REQUESTED"`, `"bookingStatus":"DECLINED"`, `"bookingStatus":null`, `"confirmedSeats":5`,
		`"bookingStatus":"CONFIRMED","confirmedSeats":0`, `"bookingStatus":"CONFIRMED","confirmedSeats":3`,
	} {
		var validation *games.ValidationError
		if _, err := edit(1, fields); !errors.As(err, &validation) {
			t.Fatalf("invalid booking %s: %v", fields, err)
		}
	}
	small, err := edit(1, `"bookingStatus":"CONFIRMED","confirmedSeats":3,"acceptBelowMinimum":true`)
	if err != nil || small.Game.MinToBook != 4 || small.Game.Roster.Capacity != 3 {
		t.Fatalf("smaller team: %+v, %v", small, err)
	}
	large, err := edit(2, `"confirmedSeats":8`)
	if err != nil || large.Game.Roster.Capacity != 6 || *large.Game.ConfirmedSeats != 8 {
		t.Fatalf("team limit: %+v, %v", large, err)
	}
	cleared, err := edit(3, `"bookingStatus":"NOT_REQUESTED"`)
	if err != nil || cleared.Management.Prebooked || cleared.Game.ConfirmedSeats != nil || cleared.Game.Roster.Capacity != 6 {
		t.Fatalf("cleared booking: %+v, %v", cleared, err)
	}
}
