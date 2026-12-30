package providers

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/LedLimon/quizzy/backend/internal/catalog"
)

type fixtureListing struct {
	listing
	body string
}

func (f fixtureListing) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method != http.MethodGet || req.URL.String() != "https://"+f.domain+f.path {
		return nil, fmt.Errorf("unexpected request %s %s", req.Method, req.URL)
	}
	return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(f.body))}, nil
}

func fixtureSchedule(t *testing.T, spec listing, body string) *schedule {
	t.Helper()
	c, err := catalog.NewClientWithTransport(spec.domain, fixtureListing{spec, body})
	if err != nil {
		t.Fatal(err)
	}
	return &schedule{spec, c}
}

func TestPetersburgFeeds(t *testing.T) {
	feeds, err := SaintPetersburg()
	if err != nil {
		t.Fatal(err)
	}
	expected := map[string]bool{"club60": true, "shakerquiz": true, "squiz": true, "albertparty": true, "ligaindigo": true}
	for _, f := range feeds {
		code := f.Provider.Code()
		if !expected[code] || !f.Direct || f.City.Name != "Санкт-Петербург" || f.City.TimeZone != "Europe/Moscow" || f.MinInterval < 3*time.Hour {
			t.Fatal("unexpected feed", code)
		}
		delete(expected, code)
	}
	if len(expected) > 0 {
		t.Fatal("missing providers", expected)
	}
}

const shakerCard = `<script id="__NEXT_DATA__" type="application/json">
{"props":{"pageProps":{"store":[
 ["GET/city/spb",{"name":"Санкт-Петербург","alias":"spb"}],
 ["GET/games/search",[
   {"id":"31b1acc2-7ffc-48fe-9dfe-c1f7da892649","event_time":"2027-01-02T19:30:00.000Z",
   "name":"Лайт","number":"2.3","price":700,"min_members_count":2,"max_members_count":10,
   "status":"Reserve","visibility":"Visible"},
   {"visibility":"Hidden"},{"status":"Finish"}]],
 ["GET/games/venue/:venue/search",[
   {"game_id":"another","name":"Другая площадка"},
   {"game_id":"31b1acc2-7ffc-48fe-9dfe-c1f7da892649","name":"Бар","street":"Литейный","house_number":"2"}]]
]}}}</script>`

const squizCard = `<div class="l26-gcard">
<a href="/game/spb-123" aria-label="Музыка #123"></a>
<div class="l26-num"><p>2</p><p>янв. сб</p><p>19:30</p></div>
<img src="/schedule/pin.svg"><div><a>Бар</a><a>Литейный 2</a></div>
<div><div><p class="l26-num">800&nbsp;₽</p></div><p>с участника</p></div>
</div>`

const albertCard = `<article class="game-column" data-game_id="432" data-place_name="Бар" data-place_address="Литейный 2">
<a class="game-item__title-link" href="/game/432">Дело #45. Вечер</a>
<time class="game-item__date" datetime="2027-01-02T19:30:00+03:00"></time>
<div class="game-item__price">900 ₽ / чел.</div><a href="/game/432/register">Запись</a>
</article>`

const indigoCard = `<div class="games" id="info">
<div class="item" data-id="731" data-name="Классика. Игра №1" data-price="700" data-address="Бар, Санкт-Петербург, Литейный 2">
<div class="date">02&nbsp;Января 2027 в 19:30</div><span class="bar">Бар</span></div></div>
<div class="item" data-id="1"><div class="date">02 Января 2027 в 19:30</div></div>`

func readSchedule(t *testing.T, code, body string) (catalog.ImportBatch, error) {
	t.Helper()
	from := club60Day(t, "2026-12-29")
	for _, spec := range spbListings {
		if spec.code == code {
			p := fixtureSchedule(t, spec, body)
			return p.Fetch(t.Context(), catalog.City{Name: club60City, TimeZone: club60Zone}, from, from.AddDate(0, 0, 14))
		}
	}
	t.Fatal("unknown code", code)
	return catalog.ImportBatch{}, nil
}

func TestPublicSchedules(t *testing.T) {
	for _, tc := range []struct {
		code, body, key, series, number string
		price                           int64
	}{
		{"shakerquiz", shakerCard, "31b1acc2-7ffc-48fe-9dfe-c1f7da892649", "Лайт", "2.3", 70000},
		{"squiz", squizCard + squizCard, "spb-123", "Музыка", "123", 80000},
		{"albertparty", albertCard, "432", "Дело", "45", 90000},
		{"ligaindigo", indigoCard, "731", "Классика. Игра", "1", 70000},
	} {
		t.Run(tc.code, func(t *testing.T) {
			b, err := readSchedule(t, tc.code, tc.body)
			if err != nil || !b.Complete || len(b.Events) != 1 || len(b.Sources) != 1 {
				t.Fatalf("%v %+v", err, b)
			}
			e := b.Events[0]
			if e.Provider != tc.code || e.ExternalKey != tc.key || e.Series != tc.series || e.Number != tc.number ||
				e.Venue != "Бар" || e.Address != "Литейный 2" || e.Format != "OFFLINE" || e.Price.Unit != "PER_PERSON" ||
				e.Price.AmountKopecks == nil || *e.Price.AmountKopecks != tc.price || e.StartsAt.Format(time.RFC3339) != "2027-01-02T19:30:00+03:00" {
				t.Fatalf("unexpected event %+v", e)
			}
			if tc.code == "shakerquiz" && (e.MinPlayers == nil || *e.MinPlayers != 2 || e.MaxPlayers == nil || *e.MaxPlayers != 10 || !strings.Contains(e.Title, "резерв")) {
				t.Fatalf("missing limits or reserve status %+v", e)
			}
			if _, err := readSchedule(t, tc.code, "<html>Проверка браузера</html>"); !errors.Is(err, catalog.ErrSchedule) {
				t.Fatalf("challenge accepted: %v", err)
			}
			moved, err := readSchedule(t, tc.code, strings.ReplaceAll(tc.body, "19:30", "20:15"))
			if err != nil || len(moved.Events) != 1 || moved.Events[0].ExternalKey != e.ExternalKey ||
				!moved.Events[0].StartsAt.Equal(e.StartsAt.Add(45*time.Minute)) {
				t.Fatalf("rescheduled game: %v %+v", err, moved)
			}
			future := strings.NewReplacer("2027-01-02", "2027-01-16", "02&nbsp;Января", "16&nbsp;Января", "<p>2</p>", "<p>16</p>")
			empty, err := readSchedule(t, tc.code, future.Replace(tc.body))
			if err != nil || !empty.Complete || len(empty.Events) != 0 || len(empty.Sources) != 1 {
				t.Fatalf("empty window: %v %+v", err, empty)
			}
			unknown, err := readSchedule(t, tc.code, strings.ReplaceAll(tc.body, fmt.Sprint(tc.price/100), "0"))
			if err != nil || len(unknown.Events) != 1 || unknown.Events[0].Price.Unit != "UNKNOWN" || unknown.Events[0].Price.AmountKopecks != nil {
				t.Fatalf("unknown price: %v %+v", err, unknown)
			}
		})
	}
}

func TestSquizWindowAndTeamPrice(t *testing.T) {
	online := strings.NewReplacer("spb-123", "online-22", "с участника", "с команды", "800", "1 490").Replace(squizCard)
	last := strings.NewReplacer("spb-123", "spb-9", "<p>2</p>", "<p>12</p>", "янв. сб", "янв. вт").Replace(squizCard)
	b, err := readSchedule(t, "squiz", online+last)
	if err != nil || !b.Complete || len(b.Events) != 1 {
		t.Fatalf("%v %+v", err, b)
	}
	e := b.Events[0]
	if e.Format != "ONLINE" || e.Venue != "" || e.Price.Unit != "PER_TEAM" || e.Price.AmountKopecks == nil || *e.Price.AmountKopecks != 149000 {
		t.Fatalf("%+v", e)
	}
	if _, err := readSchedule(t, "squiz", squizCard+strings.Replace(squizCard, "800", "900", 1)); !errors.Is(err, catalog.ErrSchedule) {
		t.Fatalf("conflicting duplicate: %v", err)
	}
	b, err = readSchedule(t, "squiz", online+squizCard+strings.Replace(squizCard, "800", "900", 1))
	if err != nil || b.Complete || len(b.Events) != 1 || b.Events[0].ExternalKey != "online-22" {
		t.Fatalf("independent game: %v %+v", err, b)
	}
}

func TestScheduleChangesAreNotCancellations(t *testing.T) {
	for code, broken := range map[string]string{
		"shakerquiz":  strings.Replace(shakerCard, "19:30:00.000Z", "22:30:00+03:00", 1),
		"albertparty": strings.Replace(albertCard, "/game/432", "/game/999", 1),
		"ligaindigo":  strings.Replace(indigoCard, "Санкт-Петербург", "Москва", 1),
		"squiz":       strings.Replace(squizCard, "янв. сб", "янв. ср", 1),
	} {
		b, err := readSchedule(t, code, broken)
		if err != nil || b.Complete || len(b.Events) != 0 || len(b.Warnings) == 0 {
			t.Errorf("%s %v %+v", code, err, b)
		}
	}
	b, err := readSchedule(t, "albertparty", strings.Replace(albertCard, "900 ₽ / чел.", "от 800 ₽", 1))
	if err != nil || len(b.Events) != 1 || b.Events[0].Price.Unit != "UNKNOWN" || b.Events[0].Price.AmountKopecks != nil {
		t.Fatalf("guessed price: %v %+v", err, b)
	}
}
