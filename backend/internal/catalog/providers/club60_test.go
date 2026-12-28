package providers

import (
	"context"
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

const club60EmptyFixture = `<main><p>Нет запланированных игр</p></main>`

type club60FixtureTransport struct {
	pages    map[string]string
	requests []string
}

func (f *club60FixtureTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method != http.MethodGet || req.URL.Scheme != "https" || req.URL.Host != club60Domain || req.URL.RawQuery != "" {
		return nil, fmt.Errorf("unexpected request: %s %s", req.Method, req.URL)
	}
	path := req.URL.Path
	f.requests = append(f.requests, path)
	if path != club60Schedule && path != club60CityPage {
		return nil, fmt.Errorf("unexpected path: %s", path)
	}
	body, found := f.pages[path]
	status := http.StatusOK
	if !found {
		status = http.StatusBadGateway
	}
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
}

func club60Fixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile("testdata/club60/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func club60FixtureProvider(t *testing.T, pages map[string]string) (catalog.QuizProvider, *club60FixtureTransport) {
	t.Helper()
	fixture := &club60FixtureTransport{pages: pages}
	client, err := catalog.NewClientWithTransport(club60Domain, fixture)
	if err != nil {
		t.Fatal(err)
	}
	return &Club60{client: client}, fixture
}

func club60Day(t *testing.T, date string) time.Time {
	t.Helper()
	loc, err := time.LoadLocation(club60Zone)
	if err != nil {
		t.Fatal(err)
	}
	d, err := time.ParseInLocation(time.DateOnly, date, loc)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func club60FetchFixture(t *testing.T, p catalog.QuizProvider, from, to string) catalog.ImportBatch {
	t.Helper()
	batch, err := p.Fetch(t.Context(), catalog.City{Name: club60City, TimeZone: club60Zone}, club60Day(t, from).UTC(), club60Day(t, to).UTC())
	if err != nil {
		t.Fatal(err)
	}
	return batch
}

func TestClub60Provider(t *testing.T) {
	schedule := string(club60Fixture(t, "schedule.html"))
	city := string(club60Fixture(t, "city.html"))
	var expected struct {
		Provider, Organizer, City, Zone, FromInclusive, ToExclusive string
		Sources                                                     map[string]struct{ URL string }
		Events                                                      []struct {
			ExternalID, EventURL, RegistrationURL, Title, League, Season, Format, Venue, Address, Warning string
			Number, MaxPlayers                                                                            *int
			StartsAt                                                                                      time.Time
			Price                                                                                         catalog.Price
			Surcharge                                                                                     *catalog.Surcharge
			PriceText                                                                                     map[string]string
		}
	}
	if err := json.Unmarshal(club60Fixture(t, "expected.json"), &expected); err != nil {
		t.Fatal(err)
	}
	t.Run("saved pages and repeat from cache", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			p, transport := club60FixtureProvider(t, map[string]string{club60Schedule: schedule, club60CityPage: city})
			batch := club60FetchFixture(t, p, expected.FromInclusive, expected.ToExclusive)
			if batch.Provider != expected.Provider || batch.City != (catalog.City{Name: expected.City, TimeZone: expected.Zone}) ||
				batch.Complete || len(batch.Warnings) != 2 || len(batch.Events) != len(expected.Events) || len(batch.Sources) != 2 ||
				!batch.FromInclusive.Equal(club60Day(t, expected.FromInclusive)) || !batch.ToExclusive.Equal(club60Day(t, expected.ToExclusive)) {
				t.Fatalf("batch: %+v", batch)
			}
			listSource, citySource := batch.Sources[0], batch.Sources[1]
			if listSource.URL != expected.Sources["schedule.html"].URL || citySource.URL != expected.Sources["city.html"].URL ||
				listSource.ReadAt.IsZero() || !citySource.ReadAt.After(listSource.ReadAt) || !batch.ReadAt.Equal(citySource.ReadAt) {
				t.Fatalf("batch provenance: %+v", batch.Sources)
			}
			for i, want := range expected.Events {
				got := batch.Events[i]
				var number string
				if want.Number != nil {
					number = strconv.Itoa(*want.Number)
				}
				sources := []catalog.Source{listSource}
				want.Price.SourceText = want.PriceText["schedule"]
				if text := want.PriceText["city"]; text != "" {
					sources = append(sources, citySource)
					want.Price.SourceText += "\n" + text
				}
				if want.Surcharge != nil {
					want.Surcharge.Unit = "UNKNOWN"
					want.Surcharge.SourceText = "депозит"
				}
				if got.ExternalKey != want.ExternalID || got.Provider != expected.Provider || got.Organizer != expected.Organizer ||
					got.EventURL != want.EventURL || got.RegistrationURL != want.RegistrationURL || got.Title != want.Title ||
					got.League != want.League || got.Number != number || got.Season != want.Season || got.Format != want.Format ||
					got.Venue != want.Venue || got.Address != want.Address || !reflect.DeepEqual(got.MaxPlayers, want.MaxPlayers) ||
					!got.StartsAt.Equal(want.StartsAt) || got.TimeZone != expected.Zone || got.StartsAt.Location().String() != expected.Zone ||
					!reflect.DeepEqual(got.Price, want.Price) || !reflect.DeepEqual(got.Surcharge, want.Surcharge) ||
					got.EndsAt != nil || got.RegistrationClosesAt != nil || !slices.Equal(got.Sources, sources) {
					t.Errorf("unexpected event for %s: %+v (price %+v, surcharge %+v)", want.ExternalID, got, got.Price, got.Surcharge)
				}
				if want.Warning != "" && !slices.ContainsFunc(batch.Warnings, func(w string) bool { return strings.Contains(w, want.ExternalID) }) {
					t.Errorf("missing warning for %s: %v", want.ExternalID, batch.Warnings)
				}
			}
			if reread := club60FetchFixture(t, p, expected.FromInclusive, expected.ToExclusive); !reflect.DeepEqual(reread, batch) {
				t.Fatalf("cache reread changed result: %+v", reread)
			}
			if !slices.Equal(transport.requests, []string{club60Schedule, club60CityPage}) {
				t.Fatalf("requests: %v", transport.requests)
			}
		})
	})
	t.Run("move and cache expiry", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			p, f := club60FixtureProvider(t, map[string]string{club60Schedule: schedule, club60CityPage: city})
			before := club60FetchFixture(t, p, "2027-01-12", "2027-01-13")
			f.pages[club60Schedule] = strings.NewReplacer("12 января, Вторник", "14 января, Четверг", "19:30", "20:00",
				"Дворец «Олимпия» - Литейный пр., д. 14", "Новый зал - Невский пр., д. 1").Replace(schedule)
			time.Sleep(6 * time.Minute)
			after := club60FetchFixture(t, p, "2027-01-14", "2027-01-15")
			if !before.Complete || !after.Complete || len(before.Events) != 1 || len(after.Events) != 1 || !after.ReadAt.After(before.ReadAt) {
				t.Fatalf("move batches: %+v -> %+v", before, after)
			}
			a, b := before.Events[0], after.Events[0]
			if a.ExternalKey != "39594" || a.ExternalKey != b.ExternalKey || a.EventURL != b.EventURL ||
				a.StartsAt.Equal(b.StartsAt) || b.StartsAt.Format(time.RFC3339) != "2027-01-14T20:00:00+03:00" ||
				b.Venue != "Новый зал" || b.Address != "Невский пр., д. 1" || a.Venue == b.Venue {
				t.Fatalf("move: %+v -> %+v", a, b)
			}
		})
	})
	t.Run("city timestamp conflict", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			p, _ := club60FixtureProvider(t, map[string]string{
				club60Schedule: schedule, club60CityPage: strings.Replace(city, "1798131600", "1798135200", 1),
			})
			batch := club60FetchFixture(t, p, "2026-12-24", "2026-12-25")
			if batch.Complete || len(batch.Events) != 0 || len(batch.Warnings) != 1 || !strings.Contains(batch.Warnings[0], "39167") {
				t.Fatalf("timestamp conflict: %+v", batch)
			}
		})
	})
	t.Run("ambiguous years without exact timestamp", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			p, _ := club60FixtureProvider(t, map[string]string{
				club60Schedule: club60TestRow("42", "1 января, Пятница", "00:00", "Онлайн", "бесплатно"), club60CityPage: club60EmptyFixture,
			})
			batch := club60FetchFixture(t, p, "2027-01-01", "2039-01-02")
			if batch.Complete || len(batch.Events) != 0 || len(batch.Warnings) != 1 {
				t.Fatalf("ambiguous years: %+v", batch)
			}
		})
	})
}

func TestClub60ProviderContract(t *testing.T) {
	const from, to = "2027-01-01", "2027-01-02"
	good := club60TestRow("42", "1 января, Пятница", "00:00", "Онлайн", "0 ₽ с команды")
	t.Run("local inclusive and exclusive boundaries", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			p, _ := club60FixtureProvider(t, map[string]string{
				club60Schedule: club60TestRow("41", "31 декабря, Четверг", "23:59", "Онлайн", "бесплатно") +
					good + club60TestRow("43", "2 января, Суббота", "00:00", "Онлайн", "бесплатно"),
				club60CityPage: club60EmptyFixture,
			})
			batch := club60FetchFixture(t, p, from, to)
			if !batch.Complete || len(batch.Events) != 1 || len(batch.Warnings) != 0 || len(batch.Sources) != 2 {
				t.Fatalf("window: %+v", batch)
			}
			event := batch.Events[0]
			if event.ExternalKey != "42" || !event.StartsAt.Equal(batch.FromInclusive) ||
				event.Price.Unit != "PER_TEAM" || event.Price.AmountKopecks == nil || *event.Price.AmountKopecks != 0 || len(event.Sources) != 1 {
				t.Fatalf("lower boundary: %+v", event)
			}
		})
	})
	t.Run("explicit empty", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			p, f := club60FixtureProvider(t, map[string]string{club60Schedule: club60EmptyFixture})
			batch := club60FetchFixture(t, p, from, to)
			if !batch.Complete || len(batch.Events) != 0 || len(batch.Warnings) != 0 || len(batch.Sources) != 1 ||
				!batch.ReadAt.Equal(batch.Sources[0].ReadAt) || !slices.Equal(f.requests, []string{club60Schedule}) {
				t.Fatalf("empty: %+v, requests: %v", batch, f.requests)
			}
		})
	})
	t.Run("missing fields and broken row", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			p, _ := club60FixtureProvider(t, map[string]string{
				club60Schedule: club60TestRow("42", "1 января, Пятница", "00:00", "", "") +
					club60TestRow("43", "1 января, Пятница", "", "Онлайн", "бесплатно"),
				club60CityPage: club60EmptyFixture,
			})
			batch := club60FetchFixture(t, p, from, to)
			if batch.Complete || len(batch.Warnings) != 3 || len(batch.Events) != 1 {
				t.Fatalf("partial: %+v", batch)
			}
			event := batch.Events[0]
			if event.Price.Unit != "UNKNOWN" || event.Price.AmountKopecks != nil || event.Price.SourceText != "" ||
				event.Venue != "" || event.Address != "" || event.Format != "" || event.RegistrationURL != "" ||
				event.Season != "" || event.MaxPlayers != nil || event.Surcharge != nil || event.EndsAt != nil {
				t.Fatalf("unknown fields: %+v", event)
			}
		})
	})
	t.Run("conflicting copies of one game", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			p, _ := club60FixtureProvider(t, map[string]string{
				club60Schedule: good + club60TestRow("42", "1 января, Пятница", "01:00", "Зал", "550 ₽ с человека"),
				club60CityPage: club60EmptyFixture,
			})
			batch := club60FetchFixture(t, p, from, to)
			if batch.Complete || len(batch.Warnings) != 1 || len(batch.Events) != 0 {
				t.Fatalf("conflicting copies: %+v", batch)
			}
		})
	})
	for _, tc := range []struct {
		name  string
		pages map[string]string
		err   error
	}{
		{"changed league layout", map[string]string{club60Schedule: strings.ReplaceAll(good, "game_application_", "game_new_")}, catalog.ErrSchedule},
		{"changed city layout", map[string]string{club60Schedule: good, club60CityPage: `<main class="game-list"></main>`}, catalog.ErrSchedule},
		{"blank body", map[string]string{club60Schedule: "  \n"}, catalog.ErrSchedule},
		{"fetch failure", map[string]string{club60Schedule: good}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p, _ := club60FixtureProvider(t, tc.pages)
				b, err := p.Fetch(t.Context(), catalog.City{Name: club60City, TimeZone: club60Zone}, club60Day(t, from), club60Day(t, to))
				var status *catalog.HTTPError
				if b.Complete || len(b.Events) != 0 || (tc.err != nil && !errors.Is(err, tc.err)) ||
					(tc.err == nil && (!errors.As(err, &status) || status.StatusCode != http.StatusBadGateway)) {
					t.Fatalf("failed read: %+v, %v", b, err)
				}
			})
		})
	}
	t.Run("reject before network", func(t *testing.T) {
		p, f := club60FixtureProvider(t, nil)
		city := catalog.City{Name: club60City, TimeZone: club60Zone}
		first, last := club60Day(t, from), club60Day(t, to)
		if _, err := p.Fetch(t.Context(), city, first.Add(time.Minute), last); !errors.Is(err, catalog.ErrInterval) {
			t.Fatalf("invalid interval: %v", err)
		}
		if _, err := p.Fetch(t.Context(), catalog.City{Name: "Москва", TimeZone: club60Zone}, first, last); err == nil {
			t.Fatal("accepted unsupported city")
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := p.Fetch(ctx, city, first, last); !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled fetch: %v", err)
		}
		if len(f.requests) != 0 {
			t.Fatalf("unexpected requests: %v", f.requests)
		}
	})
}

func club60TestRow(id, date, start, place, price string) string {
	return fmt.Sprintf(`<article id="game_application_%[1]s">
	<a class="game_application_name" href="/quizgames/game/%[1]s/">Первая лига | Игра #5</a>
	<span class="game_application_date">%[2]s</span><span class="game_application_time">%[3]s</span>
	<span class="game_application_place">%[4]s</span>
	<table><tr><td><i class="fa-ruble-sign"></i>%[5]s</td></tr></table></article>`, id, date, start, place, price)
}

func TestClub60ProviderSeparateTariffs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, _ := club60FixtureProvider(t, map[string]string{
			club60Schedule: club60TestRow("42", "1 января, Пятница", "00:00", "Зал - проспект, 10", "2 100,50 ₽ с команды + депозит 300 ₽ с человека") +
				club60TestRow("43", "1 января, Пятница", "01:00", "Онлайн", "550 руб. с человека") +
				club60TestRow("44", "1 января, Пятница", "02:00", "Онлайн", "-500 руб. с команды") +
				club60TestRow("45", "1 января, Пятница", "03:00", "Онлайн", "бесплатно"),
			club60CityPage: club60EmptyFixture,
		})
		batch := club60FetchFixture(t, p, "2027-01-01", "2027-01-02")
		if batch.Complete || len(batch.Warnings) != 1 || len(batch.Events) != 4 {
			t.Fatalf("tariff batch: %+v", batch)
		}
		team, person, invalid, free := batch.Events[0], batch.Events[1], batch.Events[2], batch.Events[3]
		if team.Price.Unit != "PER_TEAM" || team.Price.AmountKopecks == nil || *team.Price.AmountKopecks != 210050 ||
			team.Surcharge == nil || team.Surcharge.Kind != "DEPOSIT" || team.Surcharge.Unit != "PER_PERSON" ||
			team.Surcharge.AmountKopecks == nil || *team.Surcharge.AmountKopecks != 30000 || team.Surcharge.SourceText != "депозит 300 ₽ с человека" ||
			person.Price.Unit != "PER_PERSON" || person.Price.AmountKopecks == nil || *person.Price.AmountKopecks != 55000 || person.Surcharge != nil ||
			invalid.Price.Unit != "UNKNOWN" || invalid.Price.AmountKopecks != nil || invalid.Price.SourceText != "-500 руб. с команды" ||
			free.Price.Unit != "FREE" || free.Price.AmountKopecks == nil || *free.Price.AmountKopecks != 0 {
			t.Fatalf("tariffs: %+v", batch.Events)
		}
	})
}
