package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

// The synthetic adapter knows only the fixture format. Interval checks,
// normalization, provenance and network policy are shared production code.
type fixtureProvider struct {
	client *Client
	path   string
}

func (fixtureProvider) Code() string { return "fixture" }

func (p fixtureProvider) Fetch(ctx context.Context, city City, from, to time.Time) (ImportBatch, error) {
	batch, err := NewBatch(p.Code(), city, from, to)
	if err != nil {
		return ImportBatch{}, err
	}
	page, err := p.client.Get(ctx, p.path)
	if err != nil {
		return ImportBatch{}, err
	}
	var schedule struct {
		Partial bool
		Games   []struct {
			ID, Title, Venue, Registration, Unit string
			Start                                time.Time
			Kopecks                              json.RawMessage
		}
	}
	if err := json.Unmarshal(page.Body, &schedule); err != nil || schedule.Games == nil {
		return ImportBatch{}, ErrSchedule
	}
	batch.RecordSource(page.Source)
	if schedule.Partial {
		batch.Warn("missing pages")
	}
	for _, row := range schedule.Games {
		price := Price{Unit: row.Unit, SourceText: string(row.Kopecks)}
		if amount, err := strconv.ParseInt(price.SourceText, 10, 64); err == nil {
			price.AmountKopecks = &amount
		}
		batch.AddEvent(ExternalQuizEvent{
			ExternalKey: row.ID, Title: row.Title, StartsAt: row.Start,
			Venue: row.Venue, Price: price, Organizer: "Quiz",
			RegistrationURL: row.Registration,
		}, page.Source)
	}
	return batch, nil
}

func TestProviderContract(t *testing.T) {
	var requests atomic.Int32
	client := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		switch r.URL.Path {
		case "/failure":
			w.WriteHeader(http.StatusBadGateway)
		case "/blank":
			_, _ = w.Write([]byte("  "))
		default:
			body, err := os.ReadFile("testdata" + r.URL.Path + ".json")
			if err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_, _ = w.Write(body)
		}
	}))
	city := City{Name: "Санкт-Петербург", TimeZone: "Europe/Moscow"}
	loc, err := time.LoadLocation(city.TimeZone)
	if err != nil {
		t.Fatal(err)
	}
	from := time.Date(2026, 12, 31, 0, 0, 0, 0, loc)
	to := from.AddDate(0, 0, 2)
	fetch := func(t *testing.T, name string) ImportBatch {
		t.Helper()
		var p QuizProvider = fixtureProvider{client, "/" + name}
		batch, err := p.Fetch(t.Context(), city, from, to)
		if err != nil {
			t.Fatal(err)
		}
		if batch.Provider != p.Code() || batch.City != city || batch.ReadAt.IsZero() ||
			len(batch.Sources) != 1 || batch.Sources[0].URL != "https://example.com/"+name ||
			!batch.ReadAt.Equal(batch.Sources[0].ReadAt) {
			t.Fatalf("batch provenance: %+v", batch)
		}
		for _, event := range batch.Events {
			if event.Provider != p.Code() || len(event.Sources) != 1 || event.Sources[0] != batch.Sources[0] ||
				event.TimeZone != city.TimeZone || event.StartsAt.Location().String() != city.TimeZone {
				t.Fatalf("event provenance: %+v", event)
			}
		}
		return batch
	}
	t.Run("local days and known zero", func(t *testing.T) {
		b := fetch(t, "window")
		if !b.Complete || len(b.Warnings) != 0 || len(b.Events) != 2 {
			t.Fatalf("window: %+v", b)
		}
		first, last := b.Events[0], b.Events[1]
		if first.ExternalKey != "42" || !first.StartsAt.Equal(from) || first.RegistrationURL != "https://tickets.invalid/42" ||
			first.Price.AmountKopecks == nil || *first.Price.AmountKopecks != 180000 ||
			last.ExternalKey != "free" || last.Price.AmountKopecks == nil || *last.Price.AmountKopecks != 0 {
			t.Fatalf("events: %+v", b.Events)
		}
	})
	t.Run("move keeps identity", func(t *testing.T) {
		before, after := fetch(t, "window"), fetch(t, "moved")
		if len(before.Events) == 0 || len(after.Events) != 1 {
			t.Fatal("expected original and moved events")
		}
		a, b := before.Events[0], after.Events[0]
		if a.ExternalKey != b.ExternalKey || a.StartsAt.Equal(b.StartsAt) || a.Venue == b.Venue {
			t.Fatalf("move: %+v -> %+v", a, b)
		}
	})
	t.Run("explicit empty", func(t *testing.T) {
		b := fetch(t, "empty")
		if !b.Complete || len(b.Events) != 0 || len(b.Warnings) != 0 {
			t.Fatalf("empty: %+v", b)
		}
	})
	t.Run("partial", func(t *testing.T) {
		b := fetch(t, "partial")
		if b.Complete || len(b.Warnings) != 2 || len(b.Events) != 1 {
			t.Fatalf("partial: %+v", b)
		}
		event := b.Events[0]
		if event.Price.Unit != "UNKNOWN" || event.Price.AmountKopecks != nil || event.Surcharge != nil || event.MaxPlayers != nil || event.EndsAt != nil {
			t.Fatalf("unknowns: %+v", event)
		}
	})
	t.Run("bad price", func(t *testing.T) {
		b := fetch(t, "bad-price")
		if b.Complete || len(b.Warnings) != 3 || len(b.Events) != 3 {
			t.Fatalf("prices: %+v", b)
		}
		for _, event := range b.Events {
			if event.Price.AmountKopecks != nil || event.Price.Unit != "UNKNOWN" {
				t.Fatalf("invalid price: %+v", event)
			}
		}
		if b.Events[0].Price.SourceText != "-50" {
			t.Fatal("lost price evidence")
		}
	})
	for _, name := range []string{"blank", "changed", "failure"} {
		t.Run(name, func(t *testing.T) {
			p := fixtureProvider{client, "/" + name}
			b, err := p.Fetch(t.Context(), city, from, to)
			if b.Complete || len(b.Events) != 0 {
				t.Fatalf("failure looks successful: %+v", b)
			}
			if name == "failure" {
				var status *HTTPError
				if !errors.As(err, &status) || status.StatusCode != http.StatusBadGateway {
					t.Fatalf("fetch error: %v", err)
				}
			} else if !errors.Is(err, ErrSchedule) {
				t.Fatalf("parse error: %v", err)
			}
		})
	}
	t.Run("reject before network", func(t *testing.T) {
		n := requests.Load()
		p := fixtureProvider{client, "/unused"}
		for _, tc := range []struct {
			zone       string
			start, end time.Time
		}{
			{"", from, to}, {"Local", from, to}, {"Invalid/Zone", from, to},
			{city.TimeZone, from, from}, {city.TimeZone, to, from},
			{city.TimeZone, from.Add(time.Nanosecond), to},
			{city.TimeZone, from, to.Add(3 * time.Hour)},
		} {
			_, err := p.Fetch(t.Context(), City{city.Name, tc.zone}, tc.start, tc.end)
			if !errors.Is(err, ErrInterval) {
				t.Fatalf("interval %+v: %v", tc, err)
			}
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := p.Fetch(ctx, city, from, to); !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled fetch: %v", err)
		}
		if requests.Load() != n {
			t.Fatal("unexpected network request")
		}
	})
}

func TestProviderContractMultipleSources(t *testing.T) {
	city := City{Name: "Berlin", TimeZone: "Europe/Berlin"}
	// Local midnights on either side of the spring clock change are 23h apart.
	from := time.Date(2027, 3, 27, 23, 0, 0, 0, time.UTC)
	b, err := NewBatch("fixture", city, from, from.Add(23*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	list := Source{URL: "https://example.com/list", ReadAt: from}
	detail := Source{URL: "https://example.com/detail", ReadAt: from.Add(time.Minute)}
	b.RecordSource(list)
	b.AddEvent(ExternalQuizEvent{
		Title: "Quiz", StartsAt: from, EventURL: detail.URL,
		Surcharge: &Surcharge{Kind: "DEPOSIT"},
	}, list, detail)
	if !b.Complete || len(b.Events) != 1 || len(b.Sources) != 2 || !b.ReadAt.Equal(detail.ReadAt) {
		t.Fatalf("sources: %+v", b)
	}
	e := b.Events[0]
	if e.ExternalKey != detail.URL || len(e.Sources) != 2 || e.Sources[0] != list || e.Sources[1] != detail ||
		e.Surcharge == nil || e.Surcharge.AmountKopecks != nil || e.Surcharge.Unit != "UNKNOWN" {
		t.Fatalf("missing provenance or invented deposit: %+v", e)
	}
}
