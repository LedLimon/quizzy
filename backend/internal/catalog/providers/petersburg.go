package providers

import (
	"bytes"
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/LedLimon/quizzy/backend/internal/catalog"
	"github.com/PuerkitoBio/goquery"
)

// One public listing per organizer. Never follow links from the listing or
// fetch the registration, embedded API, or a URL supplied by a captain.
type listing struct {
	code, domain, path string
	parse              func(*goquery.Document, *catalog.ImportBatch, catalog.Source) error
}

var spbListings = []listing{
	{"shakerquiz", "spb.shakerquiz.ru", "/", parseShaker},
	{"squiz", "spb.squiz.ru", "/schedule", parseSquiz},
	{"albertparty", "spb.albertparty.ru", "/schedule", parseAlbert},
	{"ligaindigo", "ligaindigo.ru", "/peterburg", parseIndigo},
}

type schedule struct {
	listing
	client *catalog.Client
}

func SaintPetersburg() ([]catalog.Feed, error) {
	city := catalog.City{Name: club60City, TimeZone: club60Zone}
	club, err := NewClub60()
	if err != nil {
		return nil, err
	}
	feed := func(p catalog.QuizProvider) catalog.Feed {
		return catalog.Feed{Provider: p, City: city, Direct: true, MinInterval: 3 * time.Hour}
	}
	feeds := []catalog.Feed{feed(club)}
	for _, spec := range spbListings {
		client, err := catalog.NewClient(spec.domain)
		if err != nil {
			return nil, err
		}
		feeds = append(feeds, feed(&schedule{spec, client}))
	}
	return feeds, nil
}

func (s *schedule) Code() string { return s.code }

func (s *schedule) Fetch(ctx context.Context, city catalog.City, from, to time.Time) (catalog.ImportBatch, error) {
	batch, err := catalog.NewBatch(s.code, city, from, to)
	if err != nil {
		return catalog.ImportBatch{}, err
	}
	if !strings.EqualFold(strings.TrimSpace(city.Name), club60City) || city.TimeZone != club60Zone {
		return catalog.ImportBatch{}, catalog.ErrSource
	}
	page, err := s.client.Get(ctx, s.path)
	if err != nil {
		return catalog.ImportBatch{}, err
	}
	doc, err := goquery.NewDocumentFromReader(bytes.NewReader(page.Body))
	if err != nil {
		return catalog.ImportBatch{}, err
	}
	batch.RecordSource(page.Source)
	if err := s.parse(doc, &batch, page.Source); err != nil {
		return catalog.ImportBatch{}, fmt.Errorf("%s: %w", s.code, err)
	}
	for _, event := range batch.Events {
		if event.Price.Unit == "UNKNOWN" && event.Price.SourceText != "" {
			batch.WarnPrice(event.ExternalKey, s.code+" "+event.ExternalKey+": не распознана цена")
		}
	}
	return batch, nil
}

var (
	gameNumber  = regexp.MustCompile(`\s*[#№]\s*([0-9]+(?:\.[0-9]+)*)`)
	rubleAmount = regexp.MustCompile(`^([0-9]{1,6}|[0-9]{1,3} [0-9]{3})$`)
	digitsOnly  = regexp.MustCompile(`^[0-9]+$`)
)

func clean(s string) string { return strings.Join(strings.Fields(s), " ") }

func splitTitle(e *catalog.ExternalQuizEvent) {
	e.Series = e.Title
	if m := gameNumber.FindStringSubmatchIndex(e.Title); m != nil && m[0] > 0 {
		e.Number = e.Title[m[2]:m[3]]
		e.Series = strings.TrimSpace(e.Title[:m[0]])
	}
}

// A missing or unfamiliar tariff never becomes free or a guessed amount.
func rubles(value, unit string) catalog.Price {
	value = clean(value)
	if rubleAmount.MatchString(value) {
		n, err := strconv.ParseInt(strings.ReplaceAll(value, " ", ""), 10, 64)
		if err == nil && n > 0 {
			amount := 100 * n
			return catalog.Price{Unit: unit, AmountKopecks: &amount}
		}
	}
	return catalog.Price{Unit: "UNKNOWN", SourceText: value}
}

func parseAlbert(doc *goquery.Document, b *catalog.ImportBatch, source catalog.Source) error {
	rows := doc.Find("article.game-column")
	if rows.Length() == 0 {
		return catalog.ErrSchedule
	}
	for _, card := range rows.EachIter() {
		id := card.AttrOr("data-game_id", "")
		link := card.Find(".game-item__title-link")
		title := clean(link.Text())
		at, err := time.Parse(time.RFC3339, card.Find("time.game-item__date").AttrOr("datetime", ""))
		if err != nil || !digitsOnly.MatchString(id) || title == "" || link.AttrOr("href", "") != "/game/"+id {
			b.Warn("Эйнштейн Party: не удалось сверить игру и время начала")
			continue
		}
		cost := clean(card.Find(".game-item__price").Text())
		price := catalog.Price{Unit: "UNKNOWN", SourceText: cost}
		if value, ok := strings.CutSuffix(cost, " ₽ / чел."); ok {
			price = rubles(value, "PER_PERSON")
		}
		e := catalog.ExternalQuizEvent{
			ExternalKey: id, Organizer: "Эйнштейн Party", Title: title,
			EventURL: "https://spb.albertparty.ru/game/" + id, StartsAt: at,
			Venue: clean(card.AttrOr("data-place_name", "")), Address: clean(card.AttrOr("data-place_address", "")),
			Price: price,
		}
		if e.Venue != "" && e.Address != "" {
			e.Format = "OFFLINE"
		}
		splitTitle(&e)
		b.AddEvent(e, source)
	}
	return nil
}

func parseIndigo(doc *goquery.Document, b *catalog.ImportBatch, source catalog.Source) error {
	// The separate reservation dialog repeats the selected game with a placeholder ID.
	rows := doc.Find(".games#info > .item")
	if rows.Length() == 0 {
		return catalog.ErrSchedule
	}
	for _, row := range rows.EachIter() {
		id := row.AttrOr("data-id", "")
		title := clean(row.AttrOr("data-name", ""))
		parts := strings.Fields(strings.ToLower(row.Find(".date").Text()))
		if len(parts) != 5 || parts[3] != "в" || !digitsOnly.MatchString(id) || title == "" {
			b.Warn("Лига Индиго: неполная карточка")
			continue
		}
		stamp := fmt.Sprintf("%s-%02d-%s %s", parts[2], club60Months[parts[1]], parts[0], parts[4])
		at, err := time.ParseInLocation("2006-01-2 15:04", stamp, b.FromInclusive.Location())
		venue := clean(row.Find(".bar").Text())
		address, ok := strings.CutPrefix(clean(row.AttrOr("data-address", "")), venue+", Санкт-Петербург, ")
		if err != nil || !ok || venue == "" || address == "" {
			b.WarnEvent(id, "Лига Индиго: проверьте дату или адрес игры "+id)
			continue
		}
		e := catalog.ExternalQuizEvent{
			ExternalKey: id, Organizer: "Лига Индиго", Title: title, EventURL: source.URL,
			Format: "OFFLINE", Venue: venue, Address: address, StartsAt: at,
			Price: rubles(row.AttrOr("data-price", ""), "PER_PERSON"),
		}
		splitTitle(&e)
		b.AddEvent(e, source)
	}
	return nil
}
