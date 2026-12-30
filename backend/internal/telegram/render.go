package telegram

import (
	"cmp"
	"encoding/hex"
	"errors"
	"fmt"
	"html"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/google/uuid"
)

type PinFormat string

const (
	PinText PinFormat = "text"
	PinRich PinFormat = "rich"

	pinMediaLimit       = 50
	pinTextLimit        = 4096
	pinRichTextLimit    = 32768
	pinRichBlockLimit   = 500
	pinInlineLimit      = 100
	pinCompactTitleSize = 64
)

var (
	ErrPinOverflow = errors.New("подборка не помещается в сообщение даже в компактном виде")
	pinAppLink     = regexp.MustCompile(`^https://t\.me/\w+/\w+\?startapp=[\w-]+$`)
)

// Only draft selection is limited to 14 days. Later moves can extend the schedule.
type PinSchedule struct {
	PeriodStart time.Time
	MyGamesURL  string
	Games       []PinGame
}

// PinGame carries the display status and available actions from the snapshot.
// Capacity is the working limit. Main and Reserve list one name per player in
// roster order. Details are optional display fields such as venue and price.
type PinGame struct {
	ID             string
	TimeZone       string // Snapshot at publication. Empty uses the schedule's zone.
	StartsAt       time.Time
	EndsAt         time.Time // An ongoing game may have started before local midnight.
	Title          string
	Organizer      string
	City           string
	Icon           string
	Status         string // Omit the line when there is no public status.
	Capacity       int
	AvailableSeats int
	Main           []string
	Reserve        []string
	ReserveEnabled bool
	CanJoin        bool
	CanLeave       bool
	Details        []string
}

// PinSize counts the visible text in the units of the selected format.
type PinSize struct {
	Format PinFormat `json:"format"`
	Used   int       `json:"used"`
	Limit  int       `json:"limit"`
}

// PinPayload provides the same visible text to the preview and to Telegram.
// Its JSON fields can be embedded directly in a send or edit request.
type PinPayload struct {
	Closed      bool            `json:"-"`
	Size        PinSize         `json:"-"`
	Cards       []PinCard       `json:"-"`
	PreviewText string          `json:"-"`
	Compact     bool            `json:"-"`
	Text        string          `json:"text,omitempty"`
	ParseMode   string          `json:"parse_mode,omitempty"`
	ReplyMarkup *PinKeyboard    `json:"reply_markup,omitempty"`
	RichMessage *PinRichMessage `json:"rich_message,omitempty"`
}

type PinKeyboard struct {
	Rows [][]PinButton `json:"inline_keyboard"`
}

type PinRichMessage struct {
	Blocks              []PinRichBlock `json:"blocks"`
	SkipEntityDetection bool           `json:"skip_entity_detection"`
}

type PinRichBlock struct {
	Type    string      `json:"type"`
	Text    []any       `json:"text,omitempty"`
	Photo   *pinPhoto   `json:"photo,omitempty"`
	Align   string      `json:"align,omitempty"`
	Buttons []PinButton `json:"buttons,omitempty"`
}

type pinPhoto struct {
	Type  string `json:"type"`
	Media string `json:"media"`
}

type PinButton struct {
	Style        string `json:"style,omitempty"`
	Text         string `json:"text"`
	CallbackData string `json:"callback_data,omitempty"`
	URL          string `json:"url,omitempty"`
}

// PinCard is the public preview. Keep callbacks, URLs and Bot API markup
// out of it. Lines are literal text in both the Mini App and the chat.
type PinCard struct {
	Cover   string    `json:"cover,omitempty"`
	Lines   []PinLine `json:"lines"`
	Buttons []string  `json:"buttons,omitempty"`
}

type PinLine struct {
	Bold string `json:"bold,omitempty"`
	Text string `json:"text,omitempty"`
}

type pinEntry struct {
	cover                               string
	prefix, organizer, shortReserve     string
	shortWhen                           string
	when, title, status, seats, reserve string
	details, mainNames, reserveNames    string
	buttons                             []PinButton
}

// Render builds one message without changing the snapshot. Any error returns
// an empty payload so the caller can keep the current post intact.
func Render(schedule PinSchedule, format PinFormat) (PinPayload, error) {
	if format != PinText && format != PinRich {
		return PinPayload{}, fmt.Errorf("неизвестный формат сообщения %q", format)
	}
	if schedule.PeriodStart.IsZero() || !pinAppLink.MatchString(schedule.MyGamesURL) {
		return PinPayload{}, errors.New("для сообщения нужны начало периода и прямая ссылка на Mini App")
	}

	year, month, day := schedule.PeriodStart.Date()
	location := schedule.PeriodStart.Location()
	start := time.Date(year, month, day, 0, 0, 0, 0, location)
	games := slices.Clone(schedule.Games)
	slices.SortFunc(games, func(a, b PinGame) int {
		return cmp.Or(a.StartsAt.Compare(b.StartsAt), strings.Compare(a.ID, b.ID))
	})

	entries := make([]pinEntry, 0, len(games))
	seen := make(map[string]bool, len(games))
	mixedZones := slices.ContainsFunc(games, func(g PinGame) bool {
		return g.TimeZone != "" && g.TimeZone != location.String()
	})
	for _, game := range games {
		id, err := pinCallbackID(game.ID)
		if err != nil {
			return PinPayload{}, err
		}
		if seen[id] {
			return PinPayload{}, fmt.Errorf("повторяющийся ID игры %q", id)
		}
		seen[id] = true
		when := game.StartsAt.In(location)
		if game.StartsAt.IsZero() || (when.Before(start) && !game.EndsAt.After(start)) {
			return PinPayload{}, fmt.Errorf("игра %q за пределами периода сообщения", id)
		}
		title, status := pinDisplayText(game.Title), pinDisplayText(game.Status)
		if title == "" || game.Capacity < 1 {
			return PinPayload{}, fmt.Errorf("для игры %q нужны название и рабочий лимит", id)
		}
		// The scheduling window follows the team. Display the original wall
		// time of games published before a change of team settings.
		if game.TimeZone != "" && game.TimeZone != location.String() {
			zone, err := time.LoadLocation(game.TimeZone)
			if err != nil || game.TimeZone == "Local" {
				return PinPayload{}, fmt.Errorf("неверная зона игры %q", id)
			}
			when = when.In(zone)
		}
		date := pinDate(when, start.Year())
		shortDate := when.Format("02.01 15:04")
		if when.Year() != start.Year() {
			shortDate = when.Format("02.01.06 15:04")
		}
		if mixedZones {
			date += " · " + when.Location().String()
			shortDate += " · " + when.Location().String()
		}
		entry := pinEntry{
			when:         date,
			shortWhen:    shortDate,
			title:        title,
			status:       status,
			seats:        fmt.Sprintf("%d/%d", len(game.Main), game.Capacity),
			reserve:      fmt.Sprintf("Резерв · %d", len(game.Reserve)),
			shortReserve: fmt.Sprintf("Резерв %d", len(game.Reserve)),
			details:      pinDisplayList(game.Details, "\n"),
			mainNames:    pinDisplayList(game.Main, ", "),
			reserveNames: pinDisplayList(game.Reserve, ", "),
		}
		if len(game.Reserve) == 0 {
			if !game.ReserveEnabled {
				entry.shortReserve = "Без резерва"
			}
			switch {
			case game.AvailableSeats > 0:
				entry.reserve = fmt.Sprintf("Свободных мест · %d", game.AvailableSeats)
			case !game.ReserveEnabled:
				entry.reserve = "Резерв выключен"
			case game.CanJoin:
				entry.reserve = "Резерв открыт"
			}
		} else if game.CanJoin && len(game.Main) < game.Capacity {
			entry.reserve = fmt.Sprintf("Свободных мест · %d\n%s", game.AvailableSeats, entry.reserve)
		}
		if format == PinRich {
			entry.cover = pinCover(game)
		}
		// A photo may be omitted by the media budget or by chat permissions.
		// Keep the organizer searchable even when a logo is attached.
		if org := pinDisplayText(game.Organizer); org != "" && !strings.Contains(strings.ToLower(title), strings.ToLower(org)) {
			entry.organizer = org
		}
		if format == PinText && len(games) > 1 {
			entry.prefix = fmt.Sprintf("%d · ", len(entries)+1)
		}
		entry.buttons = pinActions(game, id, entry.prefix)
		entries = append(entries, entry)
	}
	return renderPin(entries, PinButton{Text: "Мои игры", URL: schedule.MyGamesURL}, format)
}

func pinDate(when time.Time, year int) string {
	days := [...]string{"Вс", "Пн", "Вт", "Ср", "Чт", "Пт", "Сб"}
	months := [...]string{"", "января", "февраля", "марта", "апреля", "мая", "июня", "июля", "августа", "сентября", "октября", "ноября", "декабря"}
	date := fmt.Sprintf("%s, %d %s", days[when.Weekday()], when.Day(), months[when.Month()])
	if when.Year() != year {
		date += when.Format(" 2006")
	}
	return date + " · " + when.Format("15:04")
}

func pinCallbackID(id string) (string, error) {
	// The callback handler can restore a UUID from the compact form used by the probe.
	if parsed, err := uuid.Parse(id); err == nil {
		id = hex.EncodeToString(parsed[:])
	}
	if id == "" || len(id)+2 > 64 || !utf8.ValidString(id) || strings.ContainsRune(id, ':') ||
		strings.ContainsFunc(id, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) {
		return "", errors.New("ID игры не подходит для callback Telegram")
	}
	return id, nil
}

func pinActions(game PinGame, id, prefix string) []PinButton {
	var buttons []PinButton
	join, leave := "Записаться", "Выписаться"
	if game.AvailableSeats == 0 {
		join = "В резерв"
	}

	if game.CanJoin {
		buttons = append(buttons, PinButton{Text: prefix + join, Style: "success", CallbackData: "j:" + id})
	}
	if game.CanLeave {
		buttons = append(buttons, PinButton{Text: prefix + leave, CallbackData: "l:" + id})
	}
	return buttons
}

func renderPin(entries []pinEntry, appButton PinButton, format PinFormat) (PinPayload, error) {
	rows := make([][]PinButton, 0, len(entries)+1)
	buttonCount := 1
	for _, entry := range entries {
		if len(entry.buttons) > 0 {
			rows = append(rows, entry.buttons)
			buttonCount += len(entry.buttons)
		}
	}
	rows = append(rows, []PinButton{appButton})
	if format == PinText && buttonCount > pinInlineLimit || format == PinRich && len(entries)+len(rows) > pinRichBlockLimit {
		return PinPayload{}, ErrPinOverflow
	}

	// Optional photos never displace a game or its buttons. Consecutive
	// games with the same artwork share one header.
	budget := min(pinMediaLimit, pinRichBlockLimit-len(entries)-len(rows))
	previous := ""
	for i, entry := range entries {
		if entry.cover == previous || budget <= 0 {
			entries[i].cover = ""
		} else {
			budget--
		}
		previous = entry.cover
	}

	// Remove details first, then names in the roster, then shorten game titles.
	for _, fields := range []pinLayout{
		{details: true, names: true},
		{names: true},
		{},
		{shortTitles: true},
		{minimalTitle: 24},
		{minimalTitle: 16},
	} {
		var cards []PinCard
		for _, entry := range entries {
			card := entry.card(fields)
			cards = append(cards, card)
		}
		if len(entries) == 0 {
			cards = []PinCard{{Lines: []PinLine{{Bold: "Запись закрыта"}}}}
		}
		preview := pinText(cards, false)
		size := PinSize{Format: format}
		if format == PinText {
			size.Used, size.Limit = pinUTF16Length(preview), pinTextLimit
		} else {
			size.Used, size.Limit = utf8.RuneCountInString(preview), pinRichTextLimit
		}
		if size.Used > size.Limit {
			continue
		}
		payload := PinPayload{Closed: len(entries) == 0, PreviewText: preview, Cards: cards, Compact: !fields.details, Size: size}
		if format == PinText {
			payload.Text = pinText(cards, true)
			payload.ParseMode = "HTML"
			payload.ReplyMarkup = &PinKeyboard{Rows: rows}
			return payload, nil
		}

		var blocks []PinRichBlock
		for i, card := range cards {
			if card.Cover != "" {
				blocks = append(blocks, PinRichBlock{Type: "photo", Photo: &pinPhoto{Type: "photo", Media: "attach://" + card.attachment(i)}})
			}
			blocks = append(blocks, PinRichBlock{Type: "paragraph", Text: card.richText()})
			if len(card.Buttons) > 0 {
				blocks = append(blocks, PinRichBlock{Type: "buttons", Align: "center", Buttons: entries[i].buttons})
			}
		}
		blocks = append(blocks, PinRichBlock{Type: "buttons", Align: "center", Buttons: []PinButton{appButton}})
		payload.RichMessage = &PinRichMessage{Blocks: blocks, SkipEntityDetection: true}
		return payload, nil
	}
	return PinPayload{}, ErrPinOverflow
}

type pinLayout struct {
	details, names, shortTitles bool
	minimalTitle                int
}

func (e pinEntry) card(fields pinLayout) PinCard {
	card := PinCard{Cover: e.cover}
	for _, button := range e.buttons {
		card.Buttons = append(card.Buttons, button.Text)
	}
	// Older text posts can contain many more games than the full layout
	// accommodates. Keep the actual game title, independent of the organizer.
	if fields.minimalTitle > 0 {
		card.Lines = []PinLine{
			{Bold: e.prefix + shortenPinText(e.title, fields.minimalTitle)},
			{Text: e.shortWhen},
		}
		if e.status != "" {
			card.Lines = append(card.Lines, PinLine{Text: e.status})
		}
		card.Lines = append(card.Lines, PinLine{Text: e.seats + " · " + e.shortReserve})
		return card
	}
	if fields.shortTitles {
		e.title = shortenPinText(e.title, pinCompactTitleSize)
		e.organizer = shortenPinText(e.organizer, 24)
		e.when = e.shortWhen
	}
	if e.organizer != "" {
		e.title = e.organizer + " · " + e.title
	}
	card.Lines = []PinLine{{Bold: e.prefix + e.title}, {Bold: "📅 " + e.when}}
	if fields.details && e.details != "" {
		card.Lines = append(card.Lines, PinLine{Text: e.details})
	}
	if e.status != "" {
		card.Lines = append(card.Lines, PinLine{Text: e.status})
	}
	seats, reserve := e.seats, e.reserve
	if fields.names && e.mainNames != "" {
		seats += " · " + e.mainNames
	}
	if fields.names && e.reserveNames != "" {
		reserve += " · " + e.reserveNames
	}
	card.Lines = append(card.Lines, PinLine{Bold: "Состав ", Text: seats}, PinLine{Text: reserve})
	return card
}

func pinText(cards []PinCard, markup bool) string {
	var paragraphs []string
	for _, card := range cards {
		var lines []string
		for _, line := range card.Lines {
			if markup {
				if line.Bold != "" {
					line.Bold = "<b>" + html.EscapeString(line.Bold) + "</b>"
				}
				line.Text = html.EscapeString(line.Text)
			}
			lines = append(lines, line.Bold+line.Text)
		}
		paragraphs = append(paragraphs, strings.Join(lines, "\n"))
	}
	return strings.Join(paragraphs, "\n\n")
}

func (card PinCard) richText() []any {
	var parts []any
	for i, line := range card.Lines {
		if i > 0 {
			parts = append(parts, "\n")
		}
		if line.Bold != "" {
			parts = append(parts, map[string]string{"type": "bold", "text": line.Bold})
		}
		if line.Text != "" {
			parts = append(parts, line.Text)
		}
	}
	return parts
}

func pinDisplayText(text string) string {
	return strings.Join(strings.FieldsFunc(strings.ToValidUTF8(text, "�"), func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}), " ")
}

func pinDisplayList(values []string, separator string) string {
	var parts []string
	for _, value := range values {
		if text := pinDisplayText(value); text != "" {
			parts = append(parts, text)
		}
	}
	return strings.Join(parts, separator)
}

func pinUTF16Length(text string) int {
	total := 0
	for _, r := range text {
		total += utf16.RuneLen(r)
	}
	return total
}

func shortenPinText(text string, limit int) string {
	if pinUTF16Length(text) <= limit {
		return text
	}
	remaining := limit - 1 // Reserve one unit for the ellipsis.
	for i, r := range text {
		remaining -= utf16.RuneLen(r)
		if remaining < 0 {
			return strings.TrimSpace(text[:i]) + "…"
		}
	}
	return text
}
