package games

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"net/url"
	"strings"
	"time"
	_ "time/tzdata"
	"unicode"

	"github.com/google/uuid"
)

var (
	ErrVersion = errors.New("game version conflict")
	ErrState   = errors.New("game cannot be edited")
)

type ValidationError struct {
	Field   string
	Message string
}

func (e *ValidationError) Error() string { return e.Message }

func invalidField(field, message string) error {
	return &ValidationError{Field: field, Message: message}
}

func invalidNULField(field string) error {
	return invalidField(field, "Удали недопустимый символ из поля")
}

// Description is stored with the game. It is independent of the catalog and
// keeps the season label separate from the local calendar date of StartsAt.
type Description struct {
	Organizer    *string `json:"organizer"`
	Icon         *string `json:"icon,omitempty"`
	Series       *string `json:"series"`
	League       *string `json:"league"`
	Number       *string `json:"number"`
	Season       *string `json:"season"`
	Format       string  `json:"format"`
	Venue        *string `json:"venue"`
	Address      *string `json:"address"`
	Instructions *string `json:"instructions"`
	Price        Price   `json:"price"`
	OrganizerURL *string `json:"organizerUrl"`
}

type Conditions struct {
	Description
	Title          string     `json:"title"`
	StartsAt       time.Time  `json:"startsAt"`
	EndsAt         *time.Time `json:"endsAt"`
	OrganizerLimit *int       `json:"organizerLimit"`
}

type Reminders struct {
	LocalTime      *string `json:"localTime"`
	DayBefore      bool    `json:"dayBefore"`
	TwoHoursBefore bool    `json:"twoHoursBefore"`
}

type defaults struct {
	MinToBook                  int       `json:"minToBook"`
	Capacity                   int       `json:"capacity"`
	WaitlistEnabled            bool      `json:"waitlistEnabled"`
	DeadlineMinutesBeforeStart *int      `json:"deadlineMinutesBeforeStart"`
	Reminders                  Reminders `json:"reminders"`
	ShowPrice                  bool      `json:"showPrice"`
	ShowAddress                bool      `json:"showAddress"`
}

type draftFields struct {
	Conditions
	CaptainID             *string    `json:"captainId"`
	LimitCorrectionReason *string    `json:"limitCorrectionReason"`
	MinToBook             int        `json:"minToBook"`
	Capacity              int        `json:"capacity"`
	BookingStatus         string     `json:"bookingStatus"`
	ConfirmedSeats        *int       `json:"confirmedSeats"`
	WaitlistEnabled       bool       `json:"waitlistEnabled"`
	BookingDeadlineAt     *time.Time `json:"bookingDeadlineAt"`
	Reminders             Reminders  `json:"reminders"`
	ShowPrice             bool       `json:"showPrice"`
	ShowAddress           bool       `json:"showAddress"`
	Note                  *string    `json:"note"`
}

type draft struct {
	draftFields
	ID, TeamID, TimeZone, Status          string
	City                                  *string
	CatalogEventID                        *string
	JoinCreatorID                         *string
	clearInactiveCreator                  bool
	Frozen                                bool
	awaitingPrebookingCheck               bool
	snapshot                              *gameSnapshot
	Version, RosterVersion, TimingVersion int64
	Captain                               *Person
	storedCaptainID                       *string
	captainMemberVersion                  int64
}

// decodeObject rejects unknown fields as well as absent or null required fields.
// Nullable fields required by the contract are checked by exactFields.
func decodeObject(data []byte, target any, nonnull ...string) (map[string]json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(data, &fields) != nil || fields == nil {
		return nil, invalidField("", "Ожидается объект JSON")
	}
	for _, field := range nonnull {
		if !present(fields[field]) {
			return nil, invalidField(field, "Заполни поле")
		}
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return nil, invalidField("", "Проверь поля запроса")
	}
	return fields, nil
}

func exactFields(fields map[string]json.RawMessage, keys ...string) bool {
	if len(fields) != len(keys) {
		return false
	}
	for _, key := range keys {
		if _, ok := fields[key]; !ok {
			return false
		}
	}
	return true
}

func present(value json.RawMessage) bool {
	return len(value) > 0 && !bytes.Equal(value, []byte("null"))
}

func (d *draft) apply(data json.RawMessage, creating bool) (map[string]json.RawMessage, error) {
	f := &d.draftFields
	// A PATCH merges only top-level fields. Price and reminders are replaceable objects.
	var updates map[string]json.RawMessage
	if json.Unmarshal(data, &updates) != nil || updates == nil {
		return nil, invalidField("fields", "Передай поля игры")
	}
	if creating && (!present(updates["title"]) || !present(updates["startsAt"])) {
		return nil, invalidField("fields", "Укажи название и начало игры")
	}
	for key, value := range updates {
		switch key {
		case "icon":
			if present(value) {
				if d.CatalogEventID != nil {
					return nil, invalidField("fields.icon", "Для игры из афиши используется логотип организатора")
				}
				var icon string
				if json.Unmarshal(value, &icon) != nil {
					return nil, invalidField("fields.icon", "Выбери иконку из списка")
				}
				switch icon {
				case "bulb", "timer", "music", "film", "books", "microphone":
				default:
					return nil, invalidField("fields.icon", "Выбери иконку из списка")
				}
			}
		case "bookingStatus", "confirmedSeats", "acceptBelowMinimum":
			if d.Status == "PUBLISHED" {
				return nil, invalidField("fields."+key, "После публикации меняй бронь отдельной командой")
			}
			if key != "confirmedSeats" && !present(value) {
				return nil, invalidField("fields."+key, "Заполни поле")
			}
		case "title", "startsAt", "format", "price", "minToBook", "capacity", "captainId",
			"limitCorrectionReason", "waitlistEnabled", "reminders", "showPrice", "showAddress":
			if !present(value) {
				return nil, invalidField("fields."+key, "Заполни поле")
			}
		case "organizer", "series", "league", "number", "season", "endsAt", "venue", "address",
			"instructions", "organizerLimit", "organizerUrl", "bookingDeadlineAt", "note":
			// A null clears an optional field.
		default:
			return nil, invalidField("fields", "Проверь поля игры")
		}
	}
	if raw, ok := updates["price"]; ok {
		parts, err := decodeObject(raw, &Price{}, "unit")
		if err != nil || !exactFields(parts, "unit", "amountKopecks", "extra", "sourceText") {
			return nil, invalidField("fields.price", "Передай тариф, сумму, доплату и исходное пояснение")
		}
		if present(parts["extra"]) {
			extra, err := decodeObject(parts["extra"], &Extra{}, "kind", "unit", "description")
			if err != nil || !exactFields(extra, "kind", "unit", "description", "amountKopecks") {
				return nil, invalidField("fields.price.extra", "Передай вид, тариф, сумму и пояснение")
			}
		}
		f.Price = Price{}
	}
	if raw, ok := updates["reminders"]; ok {
		parts, err := decodeObject(raw, &Reminders{}, "dayBefore", "twoHoursBefore")
		if err != nil || !exactFields(parts, "dayBefore", "twoHoursBefore", "localTime") {
			return nil, invalidField("fields.reminders", "Передай все настройки напоминаний")
		}
		f.Reminders = Reminders{}
	}
	input := struct {
		*draftFields
		AcceptBelowMinimum bool `json:"acceptBelowMinimum"`
	}{draftFields: f}
	if _, err := decodeObject(data, &input); err != nil {
		return nil, err
	}
	if err := f.validateText(); err != nil {
		return nil, err
	}
	// Apply the organizer's limit to inherited defaults before comparing
	// the offered seats with the actual minimum for this draft.
	if creating && !present(updates["capacity"]) && f.OrganizerLimit != nil && *f.OrganizerLimit < f.Capacity {
		f.Capacity = *f.OrganizerLimit
		if !present(updates["minToBook"]) {
			f.MinToBook = min(f.MinToBook, f.Capacity)
		}
	}
	if d.Status != "PUBLISHED" {
		if err := f.validateBooking(updates, input.AcceptBelowMinimum); err != nil {
			return nil, err
		}
	}
	if _, supplied := updates["format"]; supplied && f.Format != "OFFLINE" && f.Format != "ONLINE" {
		return nil, invalidField("fields.format", "Выбери очную или онлайн-игру")
	}
	return updates, nil
}

// PostgreSQL rejects U+0000 in both text columns and JSONB strings. The
// other string fields are restricted by their format, enum or ID checks.
func (f *draftFields) validateText() error {
	for _, field := range []struct {
		path  string
		value *string
	}{
		{"title", &f.Title},
		{"organizer", f.Organizer},
		{"series", f.Series},
		{"league", f.League},
		{"number", f.Number},
		{"season", f.Season},
		{"venue", f.Venue},
		{"address", f.Address},
		{"instructions", f.Instructions},
		{"limitCorrectionReason", f.LimitCorrectionReason},
		{"note", f.Note},
		{"price.unit", &f.Price.Unit},
		{"price.sourceText", f.Price.SourceText},
	} {
		if field.value != nil && strings.ContainsRune(*field.value, 0) {
			return invalidNULField("fields." + field.path)
		}
	}
	if extra := f.Price.Extra; extra != nil && strings.ContainsRune(extra.Description, 0) {
		return invalidNULField("fields.price.extra.description")
	}
	return nil
}

func (f *draftFields) validateBooking(updates map[string]json.RawMessage, acceptBelowMinimum bool) error {
	switch f.BookingStatus {
	case "NOT_REQUESTED":
		if present(updates["confirmedSeats"]) {
			return invalidField("fields.confirmedSeats", "Укажи места только для подтверждённой брони")
		}
		f.ConfirmedSeats = nil
	case "CONFIRMED":
		if f.ConfirmedSeats == nil {
			return nil
		}
		seats := *f.ConfirmedSeats
		if seats < 1 || seats > math.MaxInt32 {
			return invalidField("fields.confirmedSeats", "Укажи положительное число мест")
		}
		if seats < f.MinToBook && !acceptBelowMinimum && (present(updates["confirmedSeats"]) || present(updates["minToBook"])) {
			return invalidField("fields.acceptBelowMinimum", "Подтверди меньший состав или измени минимум")
		}
	default:
		return invalidField("fields.bookingStatus", "Выбери готовую бронь или набор без заявки")
	}
	return nil
}

func (f *draftFields) validate(zone string) error {
	f.StartsAt = f.StartsAt.UTC().Truncate(time.Microsecond)
	f.EndsAt = utc(f.EndsAt)
	f.BookingDeadlineAt = utc(f.BookingDeadlineAt)
	if strings.TrimSpace(f.Title) == "" {
		return invalidField("fields.title", "Укажи название игры")
	}
	if f.StartsAt.IsZero() || f.StartsAt.Year() < 1 || f.StartsAt.Year() > 9999 {
		return invalidField("fields.startsAt", "Укажи начало игры с часовым смещением")
	}
	if err := validateTimeZone(zone); err != nil {
		return err
	}
	if f.EndsAt != nil && (!f.EndsAt.After(f.StartsAt) || f.EndsAt.Year() > 9999) {
		return invalidField("fields.endsAt", "Окончание должно быть позже начала")
	}
	if f.BookingDeadlineAt != nil && (!f.BookingDeadlineAt.Before(f.StartsAt) || f.BookingDeadlineAt.Year() < 1) {
		return invalidField("fields.bookingDeadlineAt", "Срок подачи заявки должен быть раньше начала")
	}
	if f.MinToBook < 1 || f.Capacity < f.MinToBook || f.Capacity > math.MaxInt32 {
		return invalidField("fields.capacity", "Проверь минимум и лимит команды")
	}
	if f.OrganizerLimit != nil && (*f.OrganizerLimit < f.Capacity || *f.OrganizerLimit > math.MaxInt32) {
		return invalidField("fields.organizerLimit", "Лимит команды должен укладываться в лимит организатора")
	}
	if f.LimitCorrectionReason != nil && strings.TrimSpace(*f.LimitCorrectionReason) == "" {
		return invalidField("fields.limitCorrectionReason", "Укажи причину исправления лимита")
	}
	if f.OrganizerURL != nil && !httpsURL(*f.OrganizerURL) {
		return invalidField("fields.organizerUrl", "Укажи ссылку HTTPS")
	}
	if f.Reminders.LocalTime != nil {
		parsed, err := time.Parse("15:04", *f.Reminders.LocalTime)
		if err != nil || parsed.Format("15:04") != *f.Reminders.LocalTime {
			return invalidField("fields.reminders.localTime", "Укажи местное время в формате ЧЧ:ММ")
		}
	}
	if f.CaptainID != nil && !validID(*f.CaptainID) {
		return invalidField("fields.captainId", "Выбери участника команды")
	}
	return f.Price.validate()
}

func utc(value *time.Time) *time.Time {
	if value == nil {
		return nil
	}
	result := value.UTC().Truncate(time.Microsecond)
	return &result
}

func validateTimeZone(zone string) error {
	if _, err := time.LoadLocation(zone); err != nil || zone == "Local" || zone == "" {
		return invalidField("timeZone", "Выбери часовой пояс команды")
	}
	return nil
}

// ValidateForPublication checks conditions that may be incomplete in a draft.
// The publisher must call it again on the locked draft at confirmation.
func ValidateForPublication(c Conditions, timeZone string, now time.Time) error {
	if err := validateTimeZone(timeZone); err != nil {
		return err
	}
	if !c.StartsAt.After(now) {
		return invalidField("fields.startsAt", "Начало игры должно быть в будущем")
	}
	if c.EndsAt != nil && !c.EndsAt.After(c.StartsAt) {
		return invalidField("fields.endsAt", "Окончание должно быть позже начала")
	}
	switch c.Format {
	case "OFFLINE":
		if c.Venue == nil || strings.TrimSpace(*c.Venue) == "" {
			return invalidField("fields.venue", "Укажи площадку для очной игры")
		}
		if c.Address == nil || strings.TrimSpace(*c.Address) == "" {
			return invalidField("fields.address", "Укажи адрес для очной игры")
		}
	case "ONLINE":
		if c.Instructions == nil || strings.TrimSpace(*c.Instructions) == "" {
			return invalidField("fields.instructions", "Укажи публичные инструкции для онлайн-игры")
		}
	default:
		return invalidField("fields.format", "Выбери очную или онлайн-игру")
	}
	return nil
}

func httpsURL(raw string) bool {
	if !strings.HasPrefix(raw, "https://") || strings.IndexFunc(raw, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r) || r == '\\'
	}) >= 0 {
		return false
	}
	u, err := url.Parse(raw)
	return err == nil && u.Hostname() != "" && u.User == nil
}

func validID(id string) bool { return len(id) == 36 && uuid.Validate(id) == nil }
