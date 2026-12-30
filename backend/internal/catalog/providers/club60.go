package providers

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/LedLimon/quizzy/backend/internal/catalog"
	"github.com/PuerkitoBio/goquery"
)

const (
	club60Domain   = "club60sec.ru"
	club60Origin   = "https://" + club60Domain
	club60Schedule = "/quizgames/schedule/71/"
	club60CityPage = "/city/sankt-peterburg"
	club60City     = "Санкт-Петербург"
	club60Zone     = "Europe/Moscow"
)

var (
	club60GameLink   = regexp.MustCompile(`^(?:https://club60sec\.ru)?/quizgames/game/([0-9]+)/?$`)
	club60TicketLink = regexp.MustCompile(`^https://club60sec\.timepad\.ru/event/([0-9]+)/?$`)
	club60Number     = regexp.MustCompile(`(?i)^игра *[#№] *([0-9]+)$`)
	club60Season     = regexp.MustCompile(`(?i)сезон\s+["«]([^"»]+)["»]`)
)

// Club60 reads the Saint Petersburg league schedule and city listings.
type Club60 struct {
	client *catalog.Client
}

var _ catalog.QuizProvider = (*Club60)(nil)

func NewClub60() (*Club60, error) {
	client, err := catalog.NewClient(club60Domain)
	if err != nil {
		return nil, err
	}
	return &Club60{client: client}, nil
}

func (*Club60) Code() string { return "club60" }

func (p *Club60) Fetch(ctx context.Context, city catalog.City, from, to time.Time) (catalog.ImportBatch, error) {
	batch, err := catalog.NewBatch(p.Code(), city, from, to)
	if err != nil {
		return catalog.ImportBatch{}, err
	}
	if !strings.EqualFold(strings.TrimSpace(city.Name), club60City) || city.TimeZone != club60Zone {
		return catalog.ImportBatch{}, fmt.Errorf("club60: unsupported city %q or time zone %q", city.Name, city.TimeZone)
	}
	schedule, scheduleSource, err := p.read(ctx, club60Schedule)
	if err != nil {
		return catalog.ImportBatch{}, err
	}
	batch.RecordSource(scheduleSource)
	rows := schedule.Find(`[id^="game_application_"]`)
	if rows.Length() == 0 && club60Empty(schedule) {
		return batch, nil
	}
	cards := club60ScheduleCards(&batch, rows)
	if len(cards) == 0 {
		return catalog.ImportBatch{}, fmt.Errorf("club60 %s: %w", club60Schedule, catalog.ErrSchedule)
	}

	cityDoc, citySource, err := p.read(ctx, club60CityPage)
	if err != nil {
		return catalog.ImportBatch{}, err
	}
	cityRows := cityDoc.Find(".game")
	if cityRows.Find("[data-game-data]").Length() == 0 && !club60Empty(cityDoc) {
		return catalog.ImportBatch{}, fmt.Errorf("club60 %s: %w", club60CityPage, catalog.ErrSchedule)
	}
	batch.RecordSource(citySource)
	byTicket := make(map[string][]*goquery.Selection)
	cityRows.Each(func(_ int, card *goquery.Selection) {
		if card.Find("[data-game-data]").Length() != 1 {
			batch.Warn("club60: неполная разметка городской афиши")
			return
		}
		if id := club60Field(card, "[data-timepadid]"); id != "" {
			byTicket[id] = append(byTicket[id], card)
		}
	})

	offers := club60Offers(schedule)
	for _, card := range cards {
		if card.row != nil {
			club60AddEvent(&batch, card.row, byTicket, offers[card.key], card.key, card.title, scheduleSource, citySource)
		}
	}
	return batch, nil
}

type club60ScheduleCard struct {
	row        *goquery.Selection
	key, title string
}

func club60ScheduleCards(batch *catalog.ImportBatch, rows *goquery.Selection) []club60ScheduleCard {
	cards := make([]club60ScheduleCard, 0, rows.Length())
	byKey := make(map[string]int)
	for _, row := range rows.EachIter() {
		link := row.Find("a.game_application_name")
		id := row.AttrOr("id", "")
		key := club60GameLink.FindStringSubmatch(link.AttrOr("href", ""))
		title := club60Text(link.Text())
		if link.Length() != 1 || key == nil || id != "game_application_"+key[1] || title == "" {
			batch.Warn(fmt.Sprintf("club60 %s: нет подтверждённого ID или названия игры", id))
			continue
		}
		if i, duplicate := byKey[key[1]]; duplicate {
			if cards[i].row != nil {
				batch.WarnEvent(key[1], fmt.Sprintf("club60 %s: повторная карточка в расписании", key[1]))
				cards[i].row = nil
			}
			continue
		}
		byKey[key[1]] = len(cards)
		cards = append(cards, club60ScheduleCard{row: row, key: key[1], title: title})
	}
	return cards
}

func (p *Club60) read(ctx context.Context, path string) (*goquery.Document, catalog.Source, error) {
	page, err := p.client.Get(ctx, path)
	if err != nil {
		return nil, catalog.Source{}, fmt.Errorf("club60 %s: %w", path, err)
	}
	doc, err := goquery.NewDocumentFromReader(bytes.NewReader(page.Body))
	if err != nil {
		return nil, catalog.Source{}, fmt.Errorf("club60 %s: %w", path, err)
	}
	return doc, page.Source, nil
}

func club60Empty(doc *goquery.Document) bool {
	return strings.EqualFold(club60Text(doc.Find("body").Text()), "Нет запланированных игр")
}

func club60AddEvent(batch *catalog.ImportBatch, row *goquery.Selection, byTicket map[string][]*goquery.Selection, offers []string, key, title string, scheduleSource, citySource catalog.Source) {
	warn := func(message string) { batch.WarnEvent(key, "club60 "+key+": "+message) }
	local, ok := club60ParseDate(club60Field(row, ".game_application_date"), club60Field(row, ".game_application_time"))
	if !ok {
		warn("нет распознаваемой даты или времени игры")
		return
	}
	start, ambiguous := local.inWindow(batch.FromInclusive, batch.ToExclusive)
	if start.IsZero() && !ambiguous {
		return
	}

	event := catalog.ExternalQuizEvent{
		ExternalKey: key,
		Title:       title,
		Organizer:   "60 секунд",
		EventURL:    club60Origin + "/quizgames/game/" + key + "/",
	}
	if league, game, found := strings.Cut(title, "|"); found {
		event.League = strings.TrimSpace(league)
		if number := club60Number.FindStringSubmatch(strings.TrimSpace(game)); number != nil {
			event.Number = number[1]
		}
	}
	if event.League == "" {
		warn("нет лиги в названии игры")
	}
	place := club60Field(row, ".game_application_place")
	priceText := []string{club60Text(row.Find(".fa-ruble-sign").Closest("td").First().Text())}
	priceText = append(priceText, offers...)
	var related []catalog.Source
	var format string
	if ticket, unique := club60Ticket(row); !unique {
		warn("несколько ссылок регистрации")
	} else if ticket != "" {
		event.RegistrationURL = "https://club60sec.timepad.ru/event/" + ticket + "/"
		matches := byTicket[ticket]
		if len(matches) > 1 || len(matches) == 1 && !club60SameGame(matches[0], event) {
			warn("не подтверждено совпадение с городской афишей")
		} else if len(matches) == 1 {
			card := matches[0]
			if !club60CityDateMatches(card, local) {
				warn("расходятся дата или время в расписании и городской афише")
				return
			}
			if timestamp := club60Field(card, "[data-game-timestamp]"); timestamp != "" {
				seconds, err := strconv.ParseInt(timestamp, 10, 64)
				exact := time.Unix(seconds, 0).In(batch.FromInclusive.Location())
				if err != nil || !local.matches(exact) {
					warn("расходятся дата или время в расписании и городской афише")
					return
				}
				if exact.Before(batch.FromInclusive) || !exact.Before(batch.ToExclusive) {
					return
				}
				start, ambiguous = exact, false
			}
			if season := club60Season.FindStringSubmatch(club60Field(card, "[data-read-more]")); season != nil {
				event.Season = strings.TrimSpace(season[1])
			}
			if count, err := strconv.Atoi(club60Field(card, "[data-max-player]")); err == nil && count > 0 {
				event.MaxPlayers = &count
			}
			format = club60Format(card.AttrOr("data-format", ""))
			cityPlace := club60Field(card, "[data-location]")
			if place != "" && cityPlace != "" && !strings.EqualFold(place, cityPlace) {
				warn("расходятся площадки в расписании и городской афише")
			} else if place == "" {
				place = cityPlace
			}
			priceText = append(priceText, club60Field(card, ".game__data-item--price"))
			related = append(related, citySource)
		}
	}
	if ambiguous {
		warn("не удалось определить единственную дату игры в окне")
		return
	}
	event.StartsAt = start
	event.Format = format
	if place != "" {
		placeFormat := "OFFLINE"
		if club60Format(place) == "ONLINE" {
			placeFormat = "ONLINE"
		}
		if format != "" && format != placeFormat {
			warn("формат игры расходится с площадкой")
		}
		event.Format = placeFormat
		if event.Format == "OFFLINE" {
			event.Venue, event.Address, _ = strings.Cut(place, " - ")
		}
	}
	if event.Format == "" {
		warn("нет площадки и явного формата игры")
	}
	event.Price, event.Surcharge = club60Prices(priceText, func(message string) {
		batch.WarnPrice(key, "club60 "+key+": "+message)
	})
	batch.AddEvent(event, scheduleSource, related...)
}

func club60SameGame(card *goquery.Selection, event catalog.ExternalQuizEvent) bool {
	name := strings.ToLower(club60Field(card, "[data-name]"))
	league := strings.ToLower(event.League)
	hasDate := club60Field(card, "[data-date]") != "" || club60Field(card, "[data-game-timestamp]") != ""
	return strings.EqualFold(club60Field(card, "[data-city]"), club60City) && league != "" &&
		hasDate && (name == league || name == strings.ToLower(event.Title) || strings.HasSuffix(name, ". "+league))
}

func club60Ticket(row *goquery.Selection) (string, bool) {
	var ticket string
	for _, link := range row.Find("a[href]").EachIter() {
		match := club60TicketLink.FindStringSubmatch(link.AttrOr("href", ""))
		if match == nil {
			continue
		}
		if ticket != "" && ticket != match[1] {
			return "", false
		}
		ticket = match[1]
	}
	return ticket, true
}

func club60Format(label string) string {
	switch strings.ToLower(club60Text(label)) {
	case "онлайн", "online":
		return "ONLINE"
	case "офлайн", "оффлайн", "очно", "offline":
		return "OFFLINE"
	}
	return ""
}

func club60Field(s *goquery.Selection, selector string) string {
	return club60Text(s.Find(selector).First().Text())
}

func club60Text(text string) string { return strings.Join(strings.Fields(text), " ") }

func club60Offers(schedule *goquery.Document) map[string][]string {
	offers := make(map[string][]string)
	schedule.Find(`script[type="application/ld+json"]`).Each(func(_ int, script *goquery.Selection) {
		var data struct {
			Offers struct {
				URL, Price, PriceCurrency string
			}
		}
		if json.Unmarshal([]byte(script.Text()), &data) != nil || data.Offers.PriceCurrency != "RUB" {
			return
		}
		if key := club60GameLink.FindStringSubmatch(data.Offers.URL); key != nil {
			offers[key[1]] = append(offers[key[1]], club60Text(data.Offers.Price))
		}
	})
	return offers
}

type club60LocalDate struct {
	day     int
	month   time.Month
	weekday time.Weekday
	hour    int
	minute  int
}

var club60Months = map[string]time.Month{
	"января": time.January, "февраля": time.February, "марта": time.March,
	"апреля": time.April, "мая": time.May, "июня": time.June,
	"июля": time.July, "августа": time.August, "сентября": time.September,
	"октября": time.October, "ноября": time.November, "декабря": time.December,
}

var club60Weekdays = map[string]time.Weekday{
	"понедельник": time.Monday, "пн": time.Monday, "вторник": time.Tuesday, "вт": time.Tuesday,
	"среда": time.Wednesday, "ср": time.Wednesday, "четверг": time.Thursday, "чт": time.Thursday,
	"пятница": time.Friday, "пт": time.Friday, "суббота": time.Saturday, "сб": time.Saturday,
	"воскресенье": time.Sunday, "вс": time.Sunday,
}

func club60ParseDate(date, clock string) (club60LocalDate, bool) {
	dayMonth, weekdayText, _ := strings.Cut(strings.ToLower(date), ",")
	fields := strings.Fields(dayMonth)
	if len(fields) != 2 {
		return club60LocalDate{}, false
	}
	day, err := strconv.Atoi(fields[0])
	month := club60Months[fields[1]]
	weekday, known := club60Weekdays[strings.TrimSpace(weekdayText)]
	if err != nil || !known || month == 0 || day < 1 || day > time.Date(2000, month+1, 0, 0, 0, 0, 0, time.UTC).Day() {
		return club60LocalDate{}, false
	}
	t, err := time.Parse("15:04", clock)
	return club60LocalDate{day, month, weekday, t.Hour(), t.Minute()}, err == nil && len(clock) <= len("15:04")
}

func club60CityDateMatches(card *goquery.Selection, local club60LocalDate) bool {
	date := club60Field(card, "[data-date]")
	if date == "" {
		return true
	}
	comma := strings.LastIndexByte(date, ',')
	if comma < 0 {
		return false
	}
	parsed, ok := club60ParseDate(date[:comma], strings.TrimSpace(date[comma+1:]))
	return ok && parsed == local
}

func (d club60LocalDate) matches(t time.Time) bool {
	return t.Day() == d.day && t.Month() == d.month && t.Weekday() == d.weekday &&
		t.Hour() == d.hour && t.Minute() == d.minute && t.Second() == 0
}

// A date outside the window is ordinary. A candidate with the wrong weekday
// or several matching years requires review unless a timestamp resolves it.
func (d club60LocalDate) inWindow(from, to time.Time) (start time.Time, ambiguous bool) {
	var candidate bool
	for year := from.Year(); year <= to.Year(); year++ {
		date := time.Date(year, d.month, d.day, d.hour, d.minute, 0, 0, from.Location())
		if date.Month() != d.month || date.Before(from) || !date.Before(to) {
			continue
		}
		candidate = true
		if d.matches(date) {
			if !start.IsZero() {
				return time.Time{}, true
			}
			start = date
		}
	}
	return start, start.IsZero() && candidate
}
