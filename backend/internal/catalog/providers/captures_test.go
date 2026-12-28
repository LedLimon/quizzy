//go:build acceptance

package providers

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LedLimon/quizzy/backend/internal/catalog"
	"github.com/LedLimon/quizzy/backend/internal/storage"
	"github.com/LedLimon/quizzy/backend/internal/testutil"
)

var captures = flag.String("captures", "", "directory with two independent reads of each listing")
var day = flag.String("day", "", "first Moscow date of the import window (YYYY-MM-DD)")
var horizon = flag.Int("horizon", 14, "number of local days to import")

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
		read := func(name string) string {
			b, err := os.ReadFile(filepath.Join(*captures, name))
			if err != nil {
				t.Fatal(err)
			}
			return string(b)
		}
		club, _ := club60FixtureProvider(t, map[string]string{
			club60Schedule: read("schedule" + suffix), club60CityPage: read("city" + suffix),
		})
		pages := map[string]string{findquizSchedule: read("find" + suffix)}
		for _, file := range files {
			slug, ok := strings.CutSuffix(file.Name(), suffix)
			path := "/event/jack-quiz-spb/" + slug
			if ok && findquizEventPath.MatchString(path) {
				pages[path] = read(file.Name())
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
