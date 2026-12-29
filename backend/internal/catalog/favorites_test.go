package catalog

import (
	"testing"

	"github.com/LedLimon/quizzy/backend/internal/testutil"
)

func TestPublishedFavorites(t *testing.T) {
	ctx := t.Context()
	db := syncDB(t)
	testutil.TwoTeams(t, db)
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	// Manually created games have no catalog id. The team can still recognize
	// a series after the old edition leaves the catalog.
	_, err = tx.Exec(ctx, `INSERT INTO game(team_id, title, starts_at, time_zone, details,
 min_to_book, capacity, waitlist_enabled, reminders, status, archived_at, roster_frozen_at, roster_snapshot)
 SELECT $1, title, now()-interval '2 days', 'Europe/Moscow', details::jsonb,
 3, 6, true, '{}', 'FINISHED', now(), now(), '{}' FROM (VALUES
 ('Свояк №49', '{"organizer":"Jack Quiz","series":"Визуальный Свояк","number":"49"}'),
 ('Рок', '{"organizer":"Клуб"}'),
 ('Без организатора', '{}')
 ) AS games(title, details)`, testutil.North)
	if err != nil {
		t.Fatal(err)
	}
	history, err := publishedFavorites(ctx, tx, testutil.North)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		organizer, series, league, title string
		want                             bool
	}{
		{"JACK  QUIZ", "Визуальный свояк", "", "Свояк №50", true},
		{"Jack Quiz", "Классика", "", "Свояк №49", false},
		{"Другой клуб", "Визуальный Свояк", "", "Свояк №49", false},
		{"Клуб", "", "", " рок ", true},
		{"Клуб", "", "", "Поп", false},
		{"", "", "", "Без организатора", false},
	} {
		if history.series[seriesOf(tc.organizer, tc.series, tc.league, tc.title)] != tc.want {
			t.Errorf("unexpected favorite: %+v", tc)
		}
	}
}
