package providers

import (
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/LedLimon/quizzy/backend/internal/catalog"
	"github.com/PuerkitoBio/goquery"
)

var squizPath = regexp.MustCompile(`^/game/((?:spb|online)-[a-z0-9-]+)$`)

var squizMonths = map[string]time.Month{
	"янв": time.January, "фев": time.February, "февр": time.February, "мар": time.March, "март": time.March,
	"апр": time.April, "май": time.May, "мая": time.May, "июн": time.June, "июня": time.June, "июль": time.July, "июл": time.July, "июля": time.July,
	"авг": time.August, "сен": time.September, "сент": time.September, "окт": time.October, "ноя": time.November, "дек": time.December,
}

// The JSON-LD preview is truncated. The public cards contain the full
// schedule twice (mobile and desktop), including the stable game links.
func parseSquiz(doc *goquery.Document, b *catalog.ImportBatch, source catalog.Source) error {
	cards := doc.Find(".l26-gcard")
	if cards.Length() == 0 {
		return catalog.ErrSchedule
	}
	seen := make(map[string]catalog.ExternalQuizEvent)
	conflicts := make(map[string]bool)
	for _, card := range cards.EachIter() {
		link := card.Find(`a[aria-label][href^="/game/"]`)
		key := squizPath.FindStringSubmatch(link.AttrOr("href", ""))
		title := clean(link.AttrOr("aria-label", ""))
		date, ok := squizDate(card)
		if key == nil || link.Length() != 1 {
			b.Warn("Squiz: неполная карточка или дата")
			continue
		}
		if !ok || title == "" {
			b.WarnEvent(key[1], "Squiz: неполная карточка или дата")
			continue
		}
		at, ambiguous := date.inWindow(b.FromInclusive, b.ToExclusive)
		if ambiguous {
			b.WarnEvent(key[1], "Squiz: неоднозначная дата "+key[1])
			continue
		}
		if at.IsZero() {
			continue
		}
		e := catalog.ExternalQuizEvent{
			ExternalKey: key[1], EventURL: "https://spb.squiz.ru" + key[0],
			Organizer: "Squiz", Title: title, StartsAt: at, Price: squizPrice(card),
		}
		splitTitle(&e)
		if strings.HasPrefix(key[1], "online-") {
			e.Format = "ONLINE"
		} else {
			e.Format = "OFFLINE"
			location := card.Find(`img[src$="/pin.svg"]`).Next().Children()
			e.Venue = clean(location.Eq(0).Text())
			e.Address = clean(location.Eq(1).Text())
			if e.Venue == "" || e.Address == "" {
				b.WarnEvent(key[1], "Squiz: проверьте площадку "+key[1])
			}
		}
		if prev, ok := seen[e.ExternalKey]; ok {
			if !reflect.DeepEqual(e, prev) && !conflicts[e.ExternalKey] {
				conflicts[e.ExternalKey] = true
				b.WarnEvent(e.ExternalKey, "Squiz: расходятся копии игры "+e.ExternalKey)
			}
			continue
		}
		seen[e.ExternalKey] = e
		b.AddEvent(e, source)
	}
	if len(conflicts) > 0 {
		b.Events = slices.DeleteFunc(b.Events, func(e catalog.ExternalQuizEvent) bool { return conflicts[e.ExternalKey] })
		if len(b.Events) == 0 {
			return catalog.ErrSchedule
		}
	}
	return nil
}

func squizDate(card *goquery.Selection) (club60LocalDate, bool) {
	fields := card.Find(".l26-num > p")
	date := strings.Fields(strings.ToLower(fields.Eq(1).Text()))
	if fields.Length() != 3 || len(date) != 2 {
		return club60LocalDate{}, false
	}
	day, err := strconv.Atoi(clean(fields.Eq(0).Text()))
	name := strings.TrimSuffix(date[0], ".")
	month := squizMonths[name]
	if month == 0 {
		month = club60Months[name]
	}
	weekday, known := club60Weekdays[strings.TrimSuffix(date[1], ".")]
	clock, clockErr := time.Parse("15:04", clean(fields.Eq(2).Text()))
	if err != nil || clockErr != nil || !known || month == 0 || day < 1 || day > time.Date(2000, month+1, 0, 0, 0, 0, 0, time.UTC).Day() {
		return club60LocalDate{}, false
	}
	return club60LocalDate{day, month, weekday, clock.Hour(), clock.Minute()}, true
}

func squizPrice(card *goquery.Selection) catalog.Price {
	p := card.Find("p.l26-num")
	label := clean(p.Parent().Next().Text())
	value := clean(p.Text())
	if amount, ok := strings.CutSuffix(value, " ₽"); ok {
		switch label {
		case "с участника":
			return rubles(amount, "PER_PERSON")
		case "с команды":
			return rubles(amount, "PER_TEAM")
		}
	}
	return catalog.Price{Unit: "UNKNOWN", SourceText: clean(value + " " + label)}
}
