package providers

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/LedLimon/quizzy/backend/internal/catalog"
)

const (
	findquizVisualPath = "/event/jack-quiz-spb/362658-vizualnyy-svoyak-49"
	findquizVisualDay  = "2026-12-21"
	findquizWindowEnd  = "2027-01-06"
)

type findquizFixtureTransport struct {
	pages    map[string]string
	requests []string
}

func (f *findquizFixtureTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method != http.MethodGet || req.URL.Scheme != "https" || req.URL.Host != findquizDomain || req.URL.RawQuery != "" {
		return nil, fmt.Errorf("unexpected request: %s %s", req.Method, req.URL)
	}
	path := req.URL.Path
	f.requests = append(f.requests, path)
	body, found := f.pages[path]
	status := http.StatusOK
	if !found {
		status = http.StatusForbidden
	}
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
}

func findquizFixture(t *testing.T, name string) string {
	t.Helper()
	page, err := os.ReadFile("testdata/findquiz/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(page)
}

func findquizFixtureProvider(t *testing.T, pages map[string]string) (catalog.QuizProvider, *findquizFixtureTransport) {
	t.Helper()
	f := &findquizFixtureTransport{pages: pages}
	client, err := catalog.NewClientWithTransport(findquizDomain, f)
	if err != nil {
		t.Fatal(err)
	}
	return &FindQuiz{client: client}, f
}

func findquizReadWindow(t *testing.T, p catalog.QuizProvider, from, to string) (catalog.ImportBatch, error) {
	t.Helper()
	local := func(date string) time.Time {
		t.Helper()
		loc, err := time.LoadLocation(findquizZone)
		if err != nil {
			t.Fatal(err)
		}
		day, err := time.ParseInLocation(time.DateOnly, date, loc)
		if err != nil {
			t.Fatal(err)
		}
		return day.UTC()
	}
	return p.Fetch(t.Context(), catalog.City{Name: findquizCity, TimeZone: findquizZone}, local(from), local(to))
}

func findquizFetchFixture(t *testing.T, p catalog.QuizProvider, from, to string) catalog.ImportBatch {
	t.Helper()
	batch, err := findquizReadWindow(t, p, from, to)
	if err != nil {
		t.Fatal(err)
	}
	return batch
}

func TestFindQuizProvider(t *testing.T) {
	t.Run("foreign currency without low price", func(t *testing.T) {
		price := findquizPrice("700 рублей с человека", "USD", nil)
		if price.Unit != "UNKNOWN" || price.AmountKopecks != nil || !strings.Contains(price.SourceText, "USD") {
			t.Fatalf("conflicting currency: %+v", price)
		}
	})
	schedule := findquizFixture(t, "schedule.html")
	extra := findquizFixture(t, "schedule-extra.html")
	card := findquizFixture(t, "event-362658.html")
	listing := strings.Replace(schedule, "</ul>", extra+"</ul>", 1)

	t.Run("broken detail alongside a verified game", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			second := strings.ReplaceAll(extra, "362658", "362659")
			p, _ := findquizFixtureProvider(t, map[string]string{
				findquizSchedule:   strings.Replace(listing, "</ul>", second+"</ul>", 1),
				findquizVisualPath: card,
				strings.ReplaceAll(findquizVisualPath, "362658", "362659"): "<main>?</main>",
			})
			b := findquizFetchFixture(t, p, findquizVisualDay, findquizWindowEnd)
			if b.Complete || len(b.Events) != 1 || b.Events[0].ExternalKey != "362658" ||
				len(b.Warnings) != 1 || !strings.Contains(b.Warnings[0], "362659") {
				t.Fatalf("mixed detail pages: %+v", b)
			}
		})
	})

	t.Run("saved card, organizer and series filtering, repeat", func(t *testing.T) {
		var expected struct {
			Provider, Organizer, City, Zone, FromInclusive, ToExclusive string
			Sources                                                     map[string]struct{ URL string }
			Events                                                      []struct {
				ExternalID, EventURL, RegistrationURL, Title, Series, Format, Venue, Address, PaymentMethod string
				Number                                                                                      int
				StartsAt, EndsAt                                                                            time.Time
				MinPlayers, MaxPlayers, MinAgeYears                                                         *int
				Price                                                                                       catalog.Price
			}
			TeamExample struct {
				ExternalID string
				Capacity   int
			}
		}
		if err := json.Unmarshal([]byte(findquizFixture(t, "expected.json")), &expected); err != nil {
			t.Fatal(err)
		}
		synctest.Test(t, func(t *testing.T) {
			repeated := strings.Replace(listing, "</ul>", extra+"</ul>", 1) +
				`<ul class="fq-org-near-list">` + extra + "</ul>"
			p, f := findquizFixtureProvider(t, map[string]string{findquizSchedule: repeated, findquizVisualPath: card})
			batch := findquizFetchFixture(t, p, expected.FromInclusive, expected.ToExclusive)
			if batch.Provider != expected.Provider || batch.City != (catalog.City{Name: expected.City, TimeZone: expected.Zone}) ||
				!batch.Complete || len(batch.Warnings) != 0 || len(batch.Events) != 1 || len(batch.Sources) != 2 {
				t.Fatalf("batch: %+v", batch)
			}
			listSource, cardSource := batch.Sources[0], batch.Sources[1]
			if listSource.URL != expected.Sources["schedule.html"].URL || cardSource.URL != expected.Sources["event-362658.html"].URL ||
				listSource.ReadAt.IsZero() || cardSource.ReadAt.Sub(listSource.ReadAt) < 5*time.Second || !batch.ReadAt.Equal(cardSource.ReadAt) {
				t.Fatalf("provenance: %+v", batch.Sources)
			}
			got, want := batch.Events[0], expected.Events[0]
			want.Price.SourceText = "700 рублей с человека"
			if got.Provider != expected.Provider || got.Organizer != expected.Organizer || got.ExternalKey != want.ExternalID ||
				got.EventURL != want.EventURL || got.RegistrationURL != want.RegistrationURL || got.Cancelled ||
				got.Title != want.Title || got.Series != want.Series || got.Number != strconv.Itoa(want.Number) ||
				!got.StartsAt.Equal(want.StartsAt) || got.EndsAt == nil || !got.EndsAt.Equal(want.EndsAt) ||
				got.StartsAt.Location().String() != expected.Zone || got.EndsAt.Location().String() != expected.Zone ||
				got.TimeZone != expected.Zone || got.Format != want.Format || got.Venue != want.Venue || got.Address != want.Address ||
				!reflect.DeepEqual(got.MinPlayers, want.MinPlayers) || !reflect.DeepEqual(got.MaxPlayers, want.MaxPlayers) ||
				!reflect.DeepEqual(got.MinAgeYears, want.MinAgeYears) || !reflect.DeepEqual(got.Price, want.Price) ||
				got.PaymentMethod != want.PaymentMethod || got.Surcharge != nil || got.RegistrationClosesAt != nil ||
				!slices.Equal(got.Sources, batch.Sources) {
				t.Fatalf("event: %+v", got)
			}
			if got.ExternalKey != expected.TeamExample.ExternalID || *got.MaxPlayers != 10 || expected.TeamExample.Capacity != 8 {
				t.Fatalf("organizer limit should be 10 with a team capacity of 8: %+v", got)
			}
			if repeat := findquizFetchFixture(t, p, expected.FromInclusive, expected.ToExclusive); !reflect.DeepEqual(repeat, batch) {
				t.Fatalf("repeat changed the batch: %+v", repeat)
			}
			if !slices.Equal(f.requests, []string{findquizSchedule, findquizVisualPath}) {
				t.Fatalf("requests: %v", f.requests)
			}
		})
	})

	t.Run("move with the same external ID and local window boundaries", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			p, f := findquizFixtureProvider(t, map[string]string{findquizSchedule: listing, findquizVisualPath: card})
			before := findquizFetchFixture(t, p, findquizVisualDay, "2026-12-22")
			const movedPath = "/event/jack-quiz-spb/362658-vizualnyy-svoyak-49-perenos"
			move := strings.NewReplacer(findquizVisualPath, movedPath,
				"2026-12-21T19:30:00+03:00", "2027-01-02T21:00:00Z",
				"2026-12-21T22:00:00+03:00", "2027-01-03T02:30:00+03:00",
				"Гастробар BarBQ Night", "Новый зал", "ул. Ломоносова, д.16", "Невский пр., д. 1")
			f.pages[findquizSchedule] = move.Replace(listing)
			f.pages[movedPath] = move.Replace(card)
			time.Sleep(6 * time.Minute)
			left := findquizFetchFixture(t, p, "2027-01-02", "2027-01-03")
			after := findquizFetchFixture(t, p, "2027-01-03", "2027-01-04")
			if !before.Complete || !left.Complete || !after.Complete ||
				len(before.Events) != 1 || len(left.Events) != 0 || len(after.Events) != 1 {
				t.Fatalf("move: %+v -> %+v -> %+v", before, left, after)
			}
			got := after.Events[0]
			if got.ExternalKey != before.Events[0].ExternalKey || got.EventURL != findquizOrigin+movedPath ||
				!got.StartsAt.Equal(after.FromInclusive) || got.StartsAt.Format(time.RFC3339) != "2027-01-03T00:00:00+03:00" ||
				got.Venue != "Новый зал" || got.Address != "Невский пр., д. 1" || !after.ReadAt.After(before.ReadAt) {
				t.Fatalf("moved event: %+v", got)
			}
			if !slices.Equal(f.requests, []string{findquizSchedule, findquizVisualPath, findquizSchedule, movedPath}) {
				t.Fatalf("requests: %v", f.requests)
			}
		})
	})

	for _, tt := range []struct {
		name, old, updated, warning string
		check                       func(catalog.ExternalQuizEvent) bool
	}{
		{"price without unit", "700 рублей с человека", "700 рублей", "цены с человека",
			func(e catalog.ExternalQuizEvent) bool {
				return e.Price.Unit == "UNKNOWN" && e.Price.AmountKopecks == nil && e.Price.SourceText == "700 рублей"
			}},
		{"price conflict", `"lowPrice": "700"`, `"lowPrice": 500`, "цены с человека",
			func(e catalog.ExternalQuizEvent) bool {
				return e.Price.Unit == "UNKNOWN" && e.Price.AmountKopecks == nil && strings.Contains(e.Price.SourceText, "500 RUB")
			}},
		{"unrecognized offer amount", `"lowPrice": "700"`, `"lowPrice": "от 700"`, "цены с человека",
			func(e catalog.ExternalQuizEvent) bool {
				return e.Price.Unit == "UNKNOWN" && e.Price.AmountKopecks == nil && strings.Contains(e.Price.SourceText, "от 700")
			}},
		{"missing address", `"address": "ул. Ломоносова, д.16"`, `"address": null`, "площадки или адреса",
			func(e catalog.ExternalQuizEvent) bool {
				return e.Address == "" && e.Venue == "Гастробар BarBQ Night"
			}},
		{"missing end time", `"endDate": "2026-12-21T22:00:00+03:00"`, `"endDate": null`, "времени окончания",
			func(e catalog.ExternalQuizEvent) bool { return e.EndsAt == nil }},
		{"invalid organizer limit", "от 4 до 10 человек", "от 10 до 4 человек", "организатора на состав",
			func(e catalog.ExternalQuizEvent) bool { return e.MinPlayers == nil && e.MaxPlayers == nil }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p, _ := findquizFixtureProvider(t, map[string]string{
					findquizSchedule: listing, findquizVisualPath: strings.Replace(card, tt.old, tt.updated, 1),
				})
				batch := findquizFetchFixture(t, p, findquizVisualDay, findquizWindowEnd)
				if batch.Complete || len(batch.Events) != 1 || len(batch.Warnings) != 1 ||
					!strings.Contains(batch.Warnings[0], "362658:") || !strings.Contains(batch.Warnings[0], tt.warning) ||
					!tt.check(batch.Events[0]) {
					t.Fatalf("partial batch: %+v", batch)
				}
			})
		})
	}

	for _, tt := range []struct{ name, listing, card, warning string }{
		{"detail is another series", listing, strings.Replace(card, "Визуальный свояк #49", "Блиц #49", 1), "серия"},
		{"schedule and detail disagree", listing, strings.Replace(card, "19:30", "20:30", 1), "дата и время карточки"},
		{"detail number differs", listing, strings.Replace(card, "#49", "#50", 1), "номер"},
		{"duplicate numbers disagree", strings.Replace(listing, "</ul>",
			strings.Replace(extra, "#49", "#50", 1)+"</ul>", 1), card, "повторные строки"},
		{"duplicate dates disagree", strings.Replace(listing, "</ul>",
			strings.Replace(extra, "19:30", "20:30", 1)+"</ul>", 1), card, "повторные строки"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p, _ := findquizFixtureProvider(t, map[string]string{findquizSchedule: tt.listing, findquizVisualPath: tt.card})
				batch := findquizFetchFixture(t, p, findquizVisualDay, findquizWindowEnd)
				if batch.Complete || len(batch.Events) != 0 || len(batch.Warnings) != 1 || !strings.Contains(batch.Warnings[0], tt.warning) {
					t.Fatalf("unconfirmed event: %+v", batch)
				}
			})
		})
	}

	for _, tt := range []struct{ name, listing string }{
		{"explicit empty", "<p>Нет запланированных мероприятий</p>"},
		{"only another series", schedule},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p, f := findquizFixtureProvider(t, map[string]string{findquizSchedule: tt.listing})
			batch := findquizFetchFixture(t, p, findquizVisualDay, findquizWindowEnd)
			if !batch.Complete || len(batch.Events) != 0 || len(batch.Warnings) != 0 || len(batch.Sources) != 1 ||
				batch.ReadAt.IsZero() || !slices.Equal(f.requests, []string{findquizSchedule}) {
				t.Fatalf("empty batch: %+v, requests: %v", batch, f.requests)
			}
		})
	}

	for _, tt := range []struct{ name, listing, card string }{
		{"changed listing markup", strings.ReplaceAll(listing, "fq-org-all-list", "new-list"), card},
		{"browser check instead of listing", "<html><title>FindQuiz</title><body><script>/* browser check */</script></body></html>", card},
		{"empty listing body", "", card},
		{"unconfirmed event URL", strings.ReplaceAll(listing, findquizOrigin, "https://example.invalid"), card},
		{"changed detail markup", listing, strings.ReplaceAll(card, "application/ld+json", "application/json")},
		{"another organizer in detail", listing, strings.ReplaceAll(card, findquizSchedule, "/quiz/wow-spb")},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p, _ := findquizFixtureProvider(t, map[string]string{findquizSchedule: tt.listing, findquizVisualPath: tt.card})
				if _, err := findquizReadWindow(t, p, findquizVisualDay, findquizWindowEnd); !errors.Is(err, catalog.ErrSchedule) {
					t.Fatalf("expected ErrSchedule, got %v", err)
				}
			})
		})
	}
	t.Run("detail fetch fails", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			p, f := findquizFixtureProvider(t, map[string]string{findquizSchedule: listing})
			batch, err := findquizReadWindow(t, p, findquizVisualDay, findquizWindowEnd)
			var httpErr *catalog.HTTPError
			if !errors.As(err, &httpErr) || httpErr.StatusCode != http.StatusForbidden || batch.Complete ||
				!slices.Equal(f.requests, []string{findquizSchedule, findquizVisualPath}) {
				t.Fatalf("fetch failure: %+v, %v, requests: %v", batch, err, f.requests)
			}
		})
	})
}
