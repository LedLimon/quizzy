//go:build acceptance

package providers

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/LedLimon/quizzy/backend/internal/catalog"
	"github.com/LedLimon/quizzy/backend/internal/storage"
	"github.com/LedLimon/quizzy/backend/internal/testutil"
	"github.com/LedLimon/quizzy/backend/internal/testutil/catalogweek"
)

var captures = flag.String("captures", "", "directory with two independent reads of each listing")
var day = flag.String("day", "", "first Moscow date of the import window (YYYY-MM-DD)")
var horizon = flag.Int("horizon", 14, "number of local days to import")

// TestCapturedPetersburg exercises the production feed list and the database
// against two independent snapshots. No live HTTP transport is used.
func TestCapturedPetersburg(t *testing.T) {
	ctx := t.Context()
	db, err := storage.Open(ctx, testutil.Postgres(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := storage.Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	start := club60Day(t, *day)
	var firstCards int
	for pass := 0; pass < 2; pass++ {
		suffix := fmt.Sprintf("-%d.html", pass+1)
		at := start.Add(time.Duration(pass) * 3 * time.Hour)
		syncer := catalog.Syncer{Pool: db, Interval: 3 * time.Hour, HorizonDays: *horizon, Now: func() time.Time { return at }}
		feeds, err := SaintPetersburg()
		if err != nil {
			t.Fatal(err)
		}
		for _, feed := range feeds {
			code := feed.Provider.Code()
			switch p := feed.Provider.(type) {
			case *Club60:
				feed.Provider, _ = club60FixtureProvider(t, map[string]string{
					club60Schedule: capture(t, "schedule"+suffix), club60CityPage: capture(t, "city"+suffix),
				})
			case *schedule:
				feed.Provider = fixtureSchedule(t, p.listing, capture(t, code+suffix))
			default:
				t.Fatal("no offline fixture for", code)
			}
			if err := syncer.RunDue(ctx, feed); err != nil {
				t.Error(code, err)
				continue
			}
			var status, warnings string
			var found, changed, cards, versions, priced int
			if err := db.QueryRow(ctx, `SELECT status,warnings::text,found,changed,
				(SELECT count(DISTINCT catalog_event_id) FROM source_event WHERE provider=$1),
				(SELECT count(*) FROM source_event_version WHERE provider=$1),
				(SELECT count(*) FROM source_event WHERE provider=$1 AND data->'Price'->>'AmountKopecks' IS NOT NULL)
				FROM import_run WHERE provider=$1 AND started_at=$2`, code, at).Scan(&status, &warnings, &found, &changed, &cards, &versions, &priced); err != nil {
				t.Fatal(err)
			}
			t.Logf("%s #%d %s found=%d changed=%d cards=%d versions=%d priced=%d warnings=%.250s",
				code, pass+1, status, found, changed, cards, versions, priced, warnings)
			wantStatus := "OK"
			if found == 0 {
				wantStatus = "EMPTY"
			}
			if status != wantStatus || warnings != "[]" || found != cards || versions != cards || pass == 1 && changed != 0 {
				t.Error(code, "unexpected import result")
			}
		}
		// Different providers can share a card. Count the whole catalog as
		// well as source links so an orphaned duplicate cannot go unnoticed.
		var cards, linked int
		if err := db.QueryRow(ctx, `SELECT count(*), (SELECT count(DISTINCT catalog_event_id) FROM source_event)
			FROM catalog_event`).Scan(&cards, &linked); err != nil {
			t.Fatal(err)
		}
		t.Logf("pass %d: catalog=%d linked=%d", pass+1, cards, linked)
		if pass == 0 {
			firstCards = cards
		}
		if cards != linked || cards != firstCards {
			t.Error("catalog size or source links changed")
		}
	}
}

// TestCapturedSchedules imports the original responses without requesting
// anything else from the sites. Each pass gets a fresh, file-only transport.
func TestCapturedSchedules(t *testing.T) {
	ctx := t.Context()
	db, err := storage.Open(ctx, testutil.Postgres(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := storage.Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	start := club60Day(t, *day)
	files, err := os.ReadDir(*captures)
	if err != nil {
		t.Fatal(err)
	}
	syncer := catalog.Syncer{Pool: db, Interval: 3 * time.Hour, HorizonDays: *horizon}
	for i := 1; i <= 2; i++ {
		// Schedule both passes on the same local day without waiting three hours.
		at := start.Add(time.Duration(i) * syncer.Interval)
		syncer.Now = func() time.Time { return at }
		suffix := fmt.Sprintf("-%d.html", i)
		club, _ := club60FixtureProvider(t, map[string]string{
			club60Schedule: capture(t, "schedule"+suffix), club60CityPage: capture(t, "city"+suffix),
		})
		pages := map[string]string{findquizSchedule: capture(t, "find"+suffix)}
		for _, file := range files {
			slug, ok := strings.CutSuffix(file.Name(), suffix)
			path := "/event/jack-quiz-spb/" + slug
			if ok && findquizEventPath.MatchString(path) {
				pages[path] = capture(t, file.Name())
			}
		}
		jack, _ := findquizFixtureProvider(t, pages)
		for _, p := range []catalog.QuizProvider{club, jack} {
			feed := catalog.Feed{Provider: p, City: catalog.City{Name: club60City, TimeZone: club60Zone}, Direct: p == club}
			err := syncer.RunDue(ctx, feed)
			var status, warnings string
			var found, changed, keys, cards, versions int
			if err := db.QueryRow(ctx, `SELECT status, warnings::text, found, changed,
				(SELECT count(*) FROM source_event WHERE provider=$1),
				(SELECT count(DISTINCT catalog_event_id) FROM source_event WHERE provider=$1),
				(SELECT count(*) FROM source_event_version WHERE provider=$1)
				FROM import_run WHERE provider=$1 AND started_at=$2`, p.Code(), at).
				Scan(&status, &warnings, &found, &changed, &keys, &cards, &versions); err != nil {
				t.Fatal(err)
			}
			t.Logf("%s #%d %s found=%d changed=%d keys=%d cards=%d versions=%d warnings=%s",
				p.Code(), i, status, found, changed, keys, cards, versions, warnings)
			if err != nil {
				t.Error(err)
			} else if status != "OK" && status != "EMPTY" || keys != cards || keys != found || versions != keys {
				t.Errorf("%s #%d requires review", p.Code(), i)
			}
		}
	}
}

func capture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(*captures, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestCapturedWeek compares both original reads with the five events replayed
// by TestPublishWeekFromCatalog and the Mini App. Only calendar dates and
// observation timestamps are synthetic.
func TestCapturedWeek(t *testing.T) {
	start := club60Day(t, *day)
	city := catalog.City{Name: club60City, TimeZone: club60Zone}
	week, err := catalogweek.New(start).Fetch(t.Context(), city, start, start.AddDate(0, 0, 14))
	if err != nil || len(week.Events) != 5 {
		t.Fatalf("publication fixture: %d events, %v", len(week.Events), err)
	}
	for i := 1; i <= 2; i++ {
		p, _ := club60FixtureProvider(t, map[string]string{
			club60Schedule: capture(t, fmt.Sprintf("schedule-%d.html", i)),
			club60CityPage: capture(t, fmt.Sprintf("city-%d.html", i)),
		})
		batch, err := p.Fetch(t.Context(), city, start, start.AddDate(0, 0, *horizon))
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range week.Events {
			key := want.ExternalKey
			idx := slices.IndexFunc(batch.Events, func(e catalog.ExternalQuizEvent) bool { return e.ExternalKey == key })
			if idx < 0 {
				t.Errorf("read %d: missing event %s", i, key)
				continue
			}
			got := batch.Events[idx]
			y, m, d := want.StartsAt.Date()
			h, min, s := got.StartsAt.Clock()
			got.StartsAt = time.Date(y, m, d, h, min, s, 0, got.StartsAt.Location())
			for j := range got.Sources {
				got.Sources[j].ReadAt = start
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("read %d: conditions differ for event %s", i, key)
			}
		}
	}
}
