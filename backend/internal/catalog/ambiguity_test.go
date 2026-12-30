package catalog

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/LedLimon/quizzy/backend/internal/testutil"
)

func TestCatalogSyncAmbiguity(t *testing.T) {
	ctx := t.Context()
	db := syncDB(t)
	testutil.TwoTeams(t, db)
	now := time.Date(2027, 1, 5, 9, 0, 0, 0, time.UTC)
	s := Syncer{db, func() time.Time { return now }, time.Hour, 14}
	start := now.Add(48 * time.Hour)
	club := ExternalQuizEvent{Title: "Club", Organizer: "Quiz", League: "A", Number: "1", Venue: "Hall", StartsAt: start}
	board := club
	board.Title, board.League = "Board", ""
	distinct := board
	distinct.Organizer, distinct.League = "Other", "B"
	run := func(city City, event ExternalQuizEvent) {
		t.Helper()
		code := city.Name + event.Title
		p := synthetic{code, func(_ context.Context, c City, from, to time.Time) (ImportBatch, error) {
			b, err := NewBatch(code, c, from, to)
			if err == nil {
				event.ExternalKey = "1"
				b.AddEvent(event, Source{"https://example.org/list", now})
			}
			return b, err
		}}
		if err := s.RunDue(ctx, Feed{City: city, Provider: p}); err != nil {
			t.Error(err)
		}
	}
	const pair = `SELECT count(*)=2 AND bool_and(a.status='CHECK_REQUIRED' AND a.ambiguous_with=ARRAY[b.id])
		FROM catalog_event a JOIN catalog_event b ON a.city=b.city AND a.id<>b.id WHERE a.city=$1`
	for _, order := range []string{"direct", "reverse", "parallel"} {
		t.Run(order, func(t *testing.T) {
			city := City{order, spb.TimeZone}
			importBoth := func(second ExternalQuizEvent) {
				switch order {
				case "direct":
					run(city, club)
					run(city, second)
				case "reverse":
					run(city, second)
					run(city, club)
				case "parallel":
					var wg sync.WaitGroup
					wg.Go(func() { run(city, club) })
					wg.Go(func() { run(city, second) })
					wg.Wait()
				}
				now = now.Add(s.Interval)
			}
			importBoth(board)
			checkDB(t, db, pair, city.Name)
			var versions int
			if err := db.QueryRow(ctx, `SELECT sum(version) FROM catalog_event WHERE city=$1`, city.Name).Scan(&versions); err != nil {
				t.Fatal(err)
			}
			importBoth(distinct)
			importBoth(distinct)
			checkDB(t, db, `SELECT count(*)=2 AND sum(version)=$2 AND bool_and(status='ACTIVE' AND cardinality(ambiguous_with)=0)
				FROM catalog_event WHERE city=$1`, city.Name, versions+2)
			checkDB(t, db, `SELECT count(*)=3 FROM source_event_version v JOIN import_run r ON v.run_id=r.id WHERE r.city=$1`, city.Name)
			// Simulate the old importer having already stored both corrections.
			// A full, unchanged batch must repair the pair without new source data.
			if _, err := db.Exec(ctx, `UPDATE catalog_event a SET ambiguous_with=ARRAY[b.id],status='CHECK_REQUIRED'
				FROM catalog_event b WHERE a.city=$1 AND a.city=b.city AND a.id<>b.id`, city.Name); err != nil {
				t.Fatal(err)
			}
			importBoth(distinct)
			checkDB(t, db, `SELECT sum(version)=$2 AND bool_and(cardinality(ambiguous_with)=0)
				FROM catalog_event WHERE city=$1`, city.Name, versions+4)
			tx, err := db.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			to := start.Add(time.Hour)
			list, err := List(ctx, tx, testutil.North, Filters{City: city.Name, From: &now, To: &to}, now)
			if err != nil || len(list.Items) != 2 {
				t.Fatal(list, err)
			}
			for _, item := range list.Items {
				sel, err := Select(ctx, tx, testutil.North, item.ID, now)
				if err != nil || sel.Status != "ACTIVE" || sel.Version != item.Version || len(item.Warnings) != 0 {
					t.Fatal(item, sel, err)
				}
			}
		})
	}

	// With three candidates only the corrected card becomes selectable.
	third := board
	third.Title = "Third"
	run(spb, club)
	run(spb, board)
	run(spb, third)
	now = now.Add(s.Interval)
	run(spb, distinct)
	checkDB(t, db, `SELECT count(*)=3 AND bool_and(CASE WHEN data->>'Title'='Board'
		THEN status='ACTIVE' AND cardinality(ambiguous_with)=0
		ELSE status='CHECK_REQUIRED' AND cardinality(ambiguous_with)=1 AND
		ambiguous_with[1]=(SELECT id FROM catalog_event b WHERE b.city=a.city AND b.id<>a.id AND b.data->>'Title'<>'Board') END)
		FROM catalog_event a WHERE city=$1`, spb.Name)
	now = now.Add(s.Interval)
	run(spb, club)
	run(spb, third)
	run(spb, board)
	checkDB(t, db, `SELECT count(*)=3 AND bool_and(cardinality(ambiguous_with)=2 AND status='CHECK_REQUIRED')
		FROM catalog_event WHERE city=$1`, spb.Name)
	now = now.Add(s.Interval)
	board.Organizer, board.Venue = "", ""
	run(spb, board)
	checkDB(t, db, `SELECT count(*)=3 AND bool_and(cardinality(ambiguous_with)=2) FROM catalog_event WHERE city=$1`, spb.Name)
	checkDB(t, db, `SELECT count(*)=6 AND bool_and(cardinality(ambiguous_with)=0) FROM catalog_event WHERE city<>$1`, spb.Name)

	// A move can leave one end of the pair outside the next import window.
	// Drop both links but retain the independent stale warning there.
	city := City{"Short window", spb.TimeZone}
	later := club
	later.Title, later.StartsAt = "Later", start.Add(5*24*time.Hour)
	run(city, club)
	run(city, later)
	checkDB(t, db, pair, city.Name)
	s.HorizonDays = 3
	now = now.Add(2 * s.Interval)
	club.Organizer = "New club"
	run(city, club)
	checkDB(t, db, `SELECT count(*)=2 AND bool_and(cardinality(ambiguous_with)=0 AND
		CASE WHEN data->>'Title'='Later' THEN stale AND status='CHECK_REQUIRED'
		ELSE NOT stale AND status='ACTIVE' END) FROM catalog_event WHERE city=$1`, city.Name)
}
