package providers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/LedLimon/quizzy/backend/internal/catalog"
	"github.com/PuerkitoBio/goquery"
)

const (
	findquizDomain    = "spb.findquiz.ru"
	findquizOrigin    = "https://" + findquizDomain
	findquizSchedule  = "/quiz/jack-quiz-spb"
	findquizOrganizer = "Jack Quiz"
	findquizSlug      = "jack-quiz-spb"
	findquizSeries    = "Визуальный Свояк"
	findquizCity      = "Санкт-Петербург"
	findquizZone      = "Europe/Moscow"
)

var (
	findquizEventPath = regexp.MustCompile(`^/event/([a-z0-9-]+)/([0-9]+)-[a-z0-9-]+$`)
	findquizNumber    = regexp.MustCompile(`(?i)^визуальный свояк #([0-9]+)$`)
	findquizTeamSize  = regexp.MustCompile(`(?i)^от ([0-9]+) до ([0-9]+) человек$`)
	findquizAge       = regexp.MustCompile(`^([0-9]+)\+ лет$`)
	findquizHouse     = regexp.MustCompile(`(^| )(д\.) *([0-9])`)
	findquizPerPerson = regexp.MustCompile(`(?i)^(.+?) *(?:₽|руб\.?|рубль|рубля|рублей) *(?:с человека|за человека|/чел\.?)$`)
	findquizRubles    = regexp.MustCompile(`^([0-9]+|[0-9]{1,3}(?: [0-9]{3})+)(?:[.,]([0-9]{1,2}))?$`)
	findquizCash      = regexp.MustCompile(`(?i)^оплата (?:на месте наличными|наличными на месте)(?:,? по фактическому (?:количеству|числу) участников)?$`)
)

// FindQuiz reads Jack Quiz's Saint Petersburg listing and visual game cards.
type FindQuiz struct {
	client *catalog.Client
}

var _ catalog.QuizProvider = (*FindQuiz)(nil)

func NewFindQuiz() (*FindQuiz, error) {
	client, err := catalog.NewClient(findquizDomain)
	if err != nil {
		return nil, err
	}
	return &FindQuiz{client: client}, nil
}

func (*FindQuiz) Code() string { return "findquiz" }

func (p *FindQuiz) Fetch(ctx context.Context, city catalog.City, from, to time.Time) (catalog.ImportBatch, error) {
	batch, err := catalog.NewBatch(p.Code(), city, from, to)
	if err != nil {
		return catalog.ImportBatch{}, err
	}
	if !strings.EqualFold(strings.TrimSpace(city.Name), findquizCity) || city.TimeZone != findquizZone {
		return catalog.ImportBatch{}, fmt.Errorf("findquiz: unsupported city %q or time zone %q", city.Name, city.TimeZone)
	}
	doc, listing, err := p.read(ctx, findquizSchedule)
	if err != nil {
		return catalog.ImportBatch{}, err
	}
	batch.RecordSource(listing)
	cards, recognized := findquizCards(&batch, doc)
	if !recognized {
		return catalog.ImportBatch{}, fmt.Errorf("findquiz %s: %w", findquizSchedule, catalog.ErrSchedule)
	}
	var brokenDetail error
	for _, entry := range cards {
		if entry.path == "" || entry.start.Before(batch.FromInclusive) || !entry.start.Before(batch.ToExclusive) {
			continue
		}
		detail, source, err := p.read(ctx, entry.path)
		if err == nil {
			err = findquizAddEvent(&batch, entry, detail, listing, source)
		}
		if errors.Is(err, catalog.ErrSchedule) {
			brokenDetail = err
			batch.WarnEvent(entry.key, "findquiz "+entry.key+": не распознана карточка игры")
		} else if err != nil {
			return catalog.ImportBatch{}, err
		}
	}
	if brokenDetail != nil && len(batch.Events) == 0 {
		return catalog.ImportBatch{}, brokenDetail
	}
	return batch, nil
}

type findquizEntry struct {
	key, path, number string
	start             time.Time
}

func findquizCards(batch *catalog.ImportBatch, doc *goquery.Document) ([]findquizEntry, bool) {
	rows := doc.Find("ul.fq-org-all-list").ChildrenFiltered("li")
	recognized := rows.Length() == 0 &&
		strings.EqualFold(findquizText(doc.Find("body").Text()), "Нет запланированных мероприятий")
	var cards []findquizEntry
	byKey := make(map[string]int)
	for _, row := range rows.EachIter() {
		path := findquizPath(row.ChildrenFiltered("link[itemprop=url]"), "href")
		event := findquizEventPath.FindStringSubmatch(path)
		title := findquizValue(row.ChildrenFiltered("meta[itemprop=name]"), "content")
		organizer := findquizPath(row.ChildrenFiltered("[itemprop=organizer]").ChildrenFiltered("link[itemprop=url]"), "href")
		if !row.HasClass("fq-org-game-item") || event == nil || title == "" ||
			findquizPath(row.Find("a.info-link"), "href") != path || organizer != "/quiz/"+event[1] {
			batch.Warn("findquiz: не распознана строка афиши")
			continue
		}
		recognized = true
		number := findquizNumber.FindStringSubmatch(title)
		if event[1] != findquizSlug || number == nil {
			continue
		}
		key := event[2]
		start, err := time.Parse(time.RFC3339, findquizValue(row.ChildrenFiltered("meta[itemprop=startDate]"), "content"))
		if err != nil {
			batch.WarnEvent(key, "findquiz "+key+": нет даты или времени в афише")
			path = ""
		}
		if i, duplicate := byKey[key]; duplicate {
			if cards[i].path != "" && (cards[i].path != path || cards[i].number != number[1] || !cards[i].start.Equal(start)) {
				batch.WarnEvent(key, "findquiz "+key+": расходятся повторные строки афиши")
				cards[i].path = ""
			}
			continue
		}
		byKey[key] = len(cards)
		cards = append(cards, findquizEntry{key: key, path: path, number: number[1], start: start})
	}
	return cards, recognized
}

type findquizDetail struct {
	Type                                                            string `json:"@type"`
	Name, URL, StartDate, EndDate, EventAttendanceMode, EventStatus string
	Organizer                                                       struct{ Name, URL string }
	Location                                                        struct{ Name, Address string }
	Offers                                                          struct {
		PriceCurrency string
		LowPrice      json.RawMessage
	}
}

func findquizAddEvent(batch *catalog.ImportBatch, entry findquizEntry, doc *goquery.Document, listing, source catalog.Source) error {
	broken := fmt.Errorf("findquiz %s: %w", entry.path, catalog.ErrSchedule)
	if findquizPath(doc.Find(`link[rel=canonical]`), "href") != entry.path {
		return broken
	}
	var matches []findquizDetail
	for _, script := range doc.Find(`script[type="application/ld+json"]`).EachIter() {
		var detail findquizDetail
		if json.Unmarshal([]byte(script.Text()), &detail) == nil && detail.Type == "Event" &&
			strings.TrimPrefix(detail.URL, findquizOrigin) == entry.path {
			matches = append(matches, detail)
		}
	}
	if len(matches) != 1 {
		return broken
	}
	detail := matches[0]
	if strings.TrimPrefix(detail.Organizer.URL, findquizOrigin) != findquizSchedule ||
		!strings.EqualFold(findquizText(detail.Organizer.Name), findquizOrganizer) {
		return broken
	}
	batch.RecordSource(source)
	warn := func(message string) { batch.WarnEvent(entry.key, "findquiz "+entry.key+": "+message) }
	title := findquizText(detail.Name)
	number := findquizNumber.FindStringSubmatch(title)
	if number == nil || number[1] != entry.number {
		warn("серия или номер на карточке расходится с афишей")
		return nil
	}
	start, err := time.Parse(time.RFC3339, detail.StartDate)
	if err != nil || !start.Equal(entry.start) {
		warn("не подтверждены дата и время карточки")
		return nil
	}
	event := catalog.ExternalQuizEvent{
		ExternalKey: entry.key, EventURL: findquizOrigin + entry.path,
		Organizer: findquizOrganizer, Series: findquizSeries, Number: number[1], Title: title,
		StartsAt: start, Cancelled: detail.EventStatus == "https://schema.org/EventCancelled",
		Venue:   findquizText(detail.Location.Name),
		Address: findquizHouse.ReplaceAllString(findquizText(detail.Location.Address), "${1}${2} ${3}"),
	}
	if end, err := time.Parse(time.RFC3339, detail.EndDate); err == nil && end.After(start) {
		localEnd := end.In(batch.FromInclusive.Location())
		event.EndsAt = &localEnd
	} else {
		warn("нет подтверждённого времени окончания")
	}
	switch detail.EventAttendanceMode {
	case "https://schema.org/OfflineEventAttendanceMode":
		event.Format = "OFFLINE"
	case "https://schema.org/OnlineEventAttendanceMode":
		event.Format = "ONLINE"
	default:
		warn("нет подтверждённого формата игры")
	}
	if event.Format != "ONLINE" && (event.Venue == "" || event.Address == "") {
		warn("нет площадки или адреса")
	}
	event.MinPlayers, event.MaxPlayers = findquizPlayers(doc)
	if event.MaxPlayers == nil {
		warn("нет ограничения организатора на состав")
	}
	age, _ := findquizParameter(doc, "возраст участников")
	if match := findquizAge.FindStringSubmatch(age); match != nil {
		if years, err := strconv.Atoi(match[1]); err == nil {
			event.MinAgeYears = &years
		}
	}
	if event.MinAgeYears == nil {
		warn("нет возрастного ограничения организатора")
	}
	price, payment := findquizParameter(doc, "цена")
	event.Price = findquizPrice(price, detail.Offers.PriceCurrency, detail.Offers.LowPrice)
	if event.Price.AmountKopecks == nil {
		batch.WarnPrice(entry.key, "findquiz "+entry.key+": нет подтверждённой цены с человека")
	}
	if findquizCash.MatchString(payment) {
		event.PaymentMethod = "CASH_ON_SITE"
	} else {
		warn("нет подтверждённого способа оплаты")
	}
	batch.AddEvent(event, listing, source)
	return nil
}

func findquizPlayers(doc *goquery.Document) (*int, *int) {
	text, _ := findquizParameter(doc, "команда")
	match := findquizTeamSize.FindStringSubmatch(text)
	if match == nil {
		return nil, nil
	}
	minimum, minErr := strconv.Atoi(match[1])
	maximum, maxErr := strconv.Atoi(match[2])
	if minErr != nil || maxErr != nil || minimum <= 0 || maximum < minimum {
		return nil, nil
	}
	return &minimum, &maximum
}

func findquizParameter(doc *goquery.Document, name string) (text, hint string) {
	found := false
	for _, cell := range doc.Find(".params-ul li.cell").EachIter() {
		value := cell.ChildrenFiltered("span").First().Clone()
		label := value.ChildrenFiltered("span").First()
		if !strings.EqualFold(strings.TrimSpace(strings.TrimSuffix(findquizText(label.Text()), ":")), name) {
			continue
		}
		label.Remove()
		current := findquizText(value.Text())
		note := findquizText(cell.ChildrenFiltered(".fa-question-circle-o").Text())
		if found && (current != text || note != hint) {
			return "", ""
		}
		found, text, hint = true, current, note
	}
	return text, hint
}

func findquizPrice(text, currency string, lowPrice json.RawMessage) catalog.Price {
	// The range in AggregateOffer does not establish a per-player tariff.
	price := catalog.Price{Unit: "UNKNOWN", SourceText: text}
	match := findquizPerPerson.FindStringSubmatch(text)
	if match == nil {
		return price
	}
	amount, ok := findquizAmount(match[1])
	if !ok {
		return price
	}
	if len(lowPrice) > 0 && string(lowPrice) != "null" {
		lowText := string(lowPrice)
		var number json.Number
		if json.Unmarshal(lowPrice, &number) == nil {
			lowText = number.String()
		}
		low, valid := findquizAmount(lowText)
		if !valid || currency != "RUB" || low != amount {
			price.SourceText += "\nlowPrice: " + lowText + " " + currency
			return price
		}
	} else if currency != "" && currency != "RUB" {
		price.SourceText += "\npriceCurrency: " + currency
		return price
	}
	price.Unit, price.AmountKopecks = "PER_PERSON", &amount
	return price
}

func findquizAmount(text string) (int64, bool) {
	match := findquizRubles.FindStringSubmatch(text)
	if match == nil {
		return 0, false
	}
	rubles, err := strconv.ParseInt(strings.ReplaceAll(match[1], " ", ""), 10, 64)
	fraction, _ := strconv.ParseInt(match[2], 10, 64)
	if len(match[2]) == 1 {
		fraction *= 10
	}
	if err != nil || rubles > (1<<53-1-fraction)/100 {
		return 0, false
	}
	return rubles*100 + fraction, true
}

func (p *FindQuiz) read(ctx context.Context, path string) (*goquery.Document, catalog.Source, error) {
	page, err := p.client.Get(ctx, path)
	if err != nil {
		return nil, catalog.Source{}, fmt.Errorf("findquiz %s: %w", path, err)
	}
	doc, err := goquery.NewDocumentFromReader(bytes.NewReader(page.Body))
	if err != nil {
		return nil, catalog.Source{}, fmt.Errorf("findquiz %s: %w", path, err)
	}
	return doc, page.Source, nil
}

func findquizValue(nodes *goquery.Selection, attr string) string {
	if nodes.Length() != 1 {
		return ""
	}
	return findquizText(nodes.AttrOr(attr, ""))
}

func findquizPath(nodes *goquery.Selection, attr string) string {
	return strings.TrimPrefix(findquizValue(nodes, attr), findquizOrigin)
}

func findquizText(text string) string { return strings.Join(strings.Fields(text), " ") }
