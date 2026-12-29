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

	pinDays             = 14
	pinTextLimit        = 4096
	pinRichTextLimit    = 32768
	pinRichBlockLimit   = 500
	pinInlineLimit      = 100
	pinCompactTitleSize = 64
	pinButtonTitleSize  = 24
)

var (
	ErrPinOverflow = errors.New("расписание не помещается в закреп даже в компактном виде")
	pinAppLink     = regexp.MustCompile(`^https://t\.me/\w+/\w+\?startapp=[\w-]+$`)
)

// PinSchedule is the snapshot of visible games for 14 calendar days beginning
// on PeriodStart's date in the team's location. Supply the configured Mini App
// direct link as MyGamesURL.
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
	Status         string
	Capacity       int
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
	Size        PinSize         `json:"-"`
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
	Text    string      `json:"text,omitempty"`
	Buttons []PinButton `json:"buttons,omitempty"`
}

type PinButton struct {
	Text         string `json:"text"`
	CallbackData string `json:"callback_data,omitempty"`
	URL          string `json:"url,omitempty"`
}

type pinEntry struct {
	when, title, status, seats, reserve string
	details, mainNames, reserveNames    string
	buttons                             []PinButton
}

// Render builds a pin without changing the snapshot. Any error returns an
// empty payload so the caller can keep the current pin and reject publication.
func Render(schedule PinSchedule, format PinFormat) (PinPayload, error) {
	if format != PinText && format != PinRich {
		return PinPayload{}, fmt.Errorf("неизвестный формат закрепа %q", format)
	}
	if schedule.PeriodStart.IsZero() || !pinAppLink.MatchString(schedule.MyGamesURL) {
		return PinPayload{}, errors.New("для закрепа нужны начало периода и прямая ссылка на Mini App")
	}

	year, month, day := schedule.PeriodStart.Date()
	location := schedule.PeriodStart.Location()
	start := time.Date(year, month, day, 0, 0, 0, 0, location)
	end := start.AddDate(0, 0, pinDays)
	header := fmt.Sprintf("Квизы · %s–%s", start.Format("02.01.2006"), start.AddDate(0, 0, pinDays-1).Format("02.01.2006"))
	games := slices.Clone(schedule.Games)
	slices.SortFunc(games, func(a, b PinGame) int {
		return cmp.Or(a.StartsAt.Compare(b.StartsAt), strings.Compare(a.ID, b.ID))
	})

	entries := make([]pinEntry, 0, len(games))
	seen := make(map[string]bool, len(games))
	mixedZones := false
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
		if game.StartsAt.IsZero() || (when.Before(start) && !game.EndsAt.After(start)) || !when.Before(end) {
			return PinPayload{}, fmt.Errorf("игра %q за пределами периода закрепа", id)
		}
		title, status := pinDisplayText(game.Title), pinDisplayText(game.Status)
		if title == "" || status == "" || game.Capacity < 1 {
			return PinPayload{}, fmt.Errorf("для игры %q нужны название, статус и рабочий лимит", id)
		}
		// The scheduling window follows the team. Display the original wall
		// time of games published before a change of team settings.
		if game.TimeZone != "" && game.TimeZone != location.String() {
			zone, err := time.LoadLocation(game.TimeZone)
			if err != nil || game.TimeZone == "Local" {
				return PinPayload{}, fmt.Errorf("неверная зона игры %q", id)
			}
			mixedZones = true
			when = when.In(zone)
			status += " · " + game.TimeZone
		}
		entry := pinEntry{
			when:         when.Format("02.01 15:04"),
			title:        title,
			status:       status,
			seats:        fmt.Sprintf("%d/%d", len(game.Main), game.Capacity),
			reserve:      fmt.Sprintf("Резерв · %d", len(game.Reserve)),
			details:      pinDisplayList(game.Details, " · "),
			mainNames:    pinDisplayList(game.Main, ", "),
			reserveNames: pinDisplayList(game.Reserve, ", "),
		}
		entry.buttons = pinActions(game, id, entry, format)
		entries = append(entries, entry)
	}
	if mixedZones {
		header += " · " + location.String()
	}
	return renderPin(header, entries, PinButton{Text: "Мои игры", URL: schedule.MyGamesURL}, format)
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

func pinActions(game PinGame, id string, entry pinEntry, format PinFormat) []PinButton {
	var buttons []PinButton
	join, leave := "Записаться", "Выписаться"
	// Match roster.Join: a pending offer still appears in the reserve.
	if game.ReserveEnabled && len(game.Main)+len(game.Reserve) >= game.Capacity {
		join = "В резерв"
	}
	if format == PinText {
		label := entry.when + " " + shortenPinText(entry.title, pinButtonTitleSize)
		join, leave = label+" +", label+" −"
	}
	if game.CanJoin {
		buttons = append(buttons, PinButton{Text: join, CallbackData: "j:" + id})
	}
	if game.CanLeave {
		buttons = append(buttons, PinButton{Text: leave, CallbackData: "l:" + id})
	}
	return buttons
}

func renderPin(header string, entries []pinEntry, appButton PinButton, format PinFormat) (PinPayload, error) {
	rows := make([][]PinButton, 0, len(entries)+1)
	buttonCount := 1
	for _, entry := range entries {
		if len(entry.buttons) > 0 {
			rows = append(rows, entry.buttons)
			buttonCount += len(entry.buttons)
		}
	}
	rows = append(rows, []PinButton{appButton})
	paragraphCount := 1 + max(1, len(entries))
	if format == PinText && buttonCount > pinInlineLimit || format == PinRich && paragraphCount+len(rows) > pinRichBlockLimit {
		return PinPayload{}, ErrPinOverflow
	}

	// Remove details first, then names in the roster, then shorten game titles.
	for _, fields := range []struct {
		details, names, shortTitles bool
	}{
		{details: true, names: true},
		{names: true},
		{},
		{shortTitles: true},
	} {
		paragraphs := pinParagraphs(header, entries, fields.details, fields.names, fields.shortTitles)
		preview := strings.Join(paragraphs, "\n\n")
		size := PinSize{Format: format}
		if format == PinText {
			size.Used, size.Limit = pinUTF16Length(preview), pinTextLimit
		} else {
			size.Used, size.Limit = utf8.RuneCountInString(preview), pinRichTextLimit
		}
		if size.Used > size.Limit {
			continue
		}
		payload := PinPayload{PreviewText: preview, Compact: !fields.details, Size: size}
		if format == PinText {
			payload.Text = html.EscapeString(preview)
			payload.ParseMode = "HTML"
			payload.ReplyMarkup = &PinKeyboard{Rows: rows}
			return payload, nil
		}

		blocks := []PinRichBlock{{Type: "paragraph", Text: paragraphs[0]}}
		for i, paragraph := range paragraphs[1:] {
			blocks = append(blocks, PinRichBlock{Type: "paragraph", Text: paragraph})
			if len(entries) != 0 && len(entries[i].buttons) != 0 {
				blocks = append(blocks, PinRichBlock{Type: "buttons", Buttons: entries[i].buttons})
			}
		}
		blocks = append(blocks, PinRichBlock{Type: "buttons", Buttons: []PinButton{appButton}})
		payload.RichMessage = &PinRichMessage{Blocks: blocks, SkipEntityDetection: true}
		return payload, nil
	}
	return PinPayload{}, ErrPinOverflow
}

func pinParagraphs(header string, entries []pinEntry, details, names, shortTitles bool) []string {
	paragraphs := []string{header}
	if len(entries) == 0 {
		return append(paragraphs, "В этом периоде игр нет.")
	}
	for _, entry := range entries {
		title := entry.title
		if shortTitles {
			title = shortenPinText(title, pinCompactTitleSize)
		}
		lines := []string{entry.when + " · " + title}
		if details && entry.details != "" {
			lines = append(lines, entry.details)
		}
		seats, reserve := entry.status+" · "+entry.seats, entry.reserve
		if names && entry.mainNames != "" {
			seats += " · " + entry.mainNames
		}
		if names && entry.reserveNames != "" {
			reserve += " · " + entry.reserveNames
		}
		lines = append(lines, seats, reserve)
		paragraphs = append(paragraphs, strings.Join(lines, "\n"))
	}
	return paragraphs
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
