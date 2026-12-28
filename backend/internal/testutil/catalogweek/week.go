// Package catalogweek replays five public club60 events on the next Moscow
// week. Only the import and publication services touch the test database.
package catalogweek

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/LedLimon/quizzy/backend/internal/catalog"
)

type Week struct {
	at, monday time.Time
	scenario   string
}

func New(now time.Time) *Week {
	local := now.In(time.FixedZone("MSK", 3*3600))
	y, m, d := local.Date()
	next := 7 - (int(local.Weekday())+6)%7
	return &Week{scenario: "initial", at: now, monday: time.Date(y, m, d+next, 19, 30, 0, 0, local.Location())}
}

func (w *Week) Code() string { return "club60" }

func (w *Week) Fetch(_ context.Context, city catalog.City, from, to time.Time) (catalog.ImportBatch, error) {
	b, err := catalog.NewBatch(w.Code(), city, from, to)
	if err != nil {
		return b, err
	}
	source := catalog.Source{URL: "https://club60sec.ru/quizgames/schedule/71/", ReadAt: w.at}
	b.RecordSource(source)
	switch w.scenario {
	case "broken":
		return catalog.ImportBatch{}, catalog.ErrSchedule
	case "empty":
		return b, nil
	case "initial", "move", "revision", "missing":
	default:
		return b, fmt.Errorf("unknown schedule %q", w.scenario)
	}
	// Public fields from 28 Dec 2026. Dates and subsequent changes are simulated.
	for i, row := range []struct{ key, league, number string }{
		{"39591", "Открытая лига", "5"}, {"39594", "Первая лига", "5"},
		{"39592", "Открытая лига", "6"}, {"39595", "Первая лига", "6"},
		{"39593", "Открытая лига", "7"},
	} {
		e := catalog.ExternalQuizEvent{
			ExternalKey: row.key, EventURL: "https://club60sec.ru/quizgames/game/" + row.key + "/",
			Organizer: "60 секунд", League: row.league, Number: row.number, Title: row.league + " | Игра #" + row.number,
			StartsAt: w.monday.AddDate(0, 0, i), Format: "OFFLINE",
			Venue: "Дворец «Олимпия»", Address: "Литейный пр., д. 14",
			Price: catalog.Price{Unit: "PER_PERSON", AmountKopecks: new(int64(55000)), SourceText: "550 руб. с человека"},
		}
		if row.league == "Первая лига" {
			e.Price = catalog.Price{Unit: "PER_TEAM", AmountKopecks: new(int64(210000)), SourceText: "2100 руб. с команды + депозит"}
			e.Surcharge = &catalog.Surcharge{Kind: "DEPOSIT", Price: catalog.Price{Unit: "UNKNOWN", SourceText: "депозит"}}
		}
		if i == 0 && w.scenario != "initial" {
			if w.scenario == "missing" {
				continue
			}
			e.StartsAt = e.StartsAt.Add(time.Hour)
			e.Venue = "Малый зал"
			if w.scenario == "revision" {
				e.Venue = "Большой зал"
			}
		}
		b.AddEvent(e, source)
	}
	return b, nil
}

func (w *Week) Import(t *testing.T, db *pgxpool.Pool, scenario string) {
	t.Helper()
	w.scenario = scenario
	s := catalog.Syncer{Pool: db, Now: func() time.Time { return w.at }, HorizonDays: 14, Interval: time.Minute}
	err := s.RunDue(t.Context(), catalog.Feed{Provider: w, Direct: true,
		City: catalog.City{Name: "Санкт-Петербург", TimeZone: "Europe/Moscow"}})
	if scenario == "broken" {
		if !errors.Is(err, catalog.ErrSchedule) {
			t.Fatalf("expected unrecognized schedule, got %v", err)
		}
	} else if err != nil {
		t.Fatal(err)
	}
	w.at = w.at.Add(s.Interval)
}
