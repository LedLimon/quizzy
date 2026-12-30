package catalog

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// Source records the time of the original read, including on cache hits.
type Source struct {
	URL    string
	ReadAt time.Time
}

type ImportBatch struct {
	Provider      string
	City          City
	FromInclusive time.Time
	ToExclusive   time.Time
	ReadAt        time.Time // latest source read
	Sources       []Source
	Events        []ExternalQuizEvent
	Complete      bool
	Warnings      []string
	review        map[string]string // external key -> reason, independent of coverage
}

// ExternalQuizEvent is keyed by Provider and ExternalKey (ID or stable
// canonical URL). RegistrationURL is for display only. Sources identify
// the pages contributing to this event, which may differ from EventURL.
type ExternalQuizEvent struct {
	Provider, ExternalKey     string
	Sources                   []Source
	EventURL, RegistrationURL string
	Cancelled                 bool `json:",omitempty"` // only an explicit notice from the source

	Organizer, Series, League           string
	Number, Season, Title               string
	StartsAt                            time.Time
	TimeZone                            string
	EndsAt, RegistrationClosesAt        *time.Time
	Format, Venue, Address              string
	MinPlayers, MaxPlayers, MinAgeYears *int

	Price         Price
	PaymentMethod string
	Surcharge     *Surcharge
}

// Amounts are integer kopecks. A nil amount means unknown, including
// a deposit of unspecified size. Keep the original text for review.
type Price struct {
	Unit          string // PER_PERSON, PER_TEAM, FREE or UNKNOWN
	AmountKopecks *int64
	SourceText    string
}

type Surcharge struct {
	Kind string // MIN_ORDER, DEPOSIT or OTHER
	Price
}

// RecordSource records a recognized page even if it contributed no events.
func (b *ImportBatch) RecordSource(source Source) {
	if slices.Contains(b.Sources, source) {
		return
	}
	b.Sources = append(b.Sources, source)
	if source.ReadAt.After(b.ReadAt) {
		b.ReadAt = source.ReadAt
	}
}

// Warn records incomplete coverage. It cannot discredit unrelated rows.
// Reject an unrecognizable page with ErrSchedule instead.
func (b *ImportBatch) Warn(message string) {
	b.Complete = false
	b.Warnings = append(b.Warnings, message)
}

// WarnEvent also marks this key for review, even if the row has to be
// skipped and only the previous observation is available.
func (b *ImportBatch) WarnEvent(key, message string) {
	b.Warn(message)
	if key == "" {
		return
	}
	if b.review == nil {
		b.review = make(map[string]string)
	}
	if b.review[key] == "" {
		b.review[key] = "DETAILS"
	}
}

func (b *ImportBatch) WarnPrice(key, message string) {
	b.WarnEvent(key, message)
	if key != "" {
		b.review[key] = "PRICE"
	}
}

// AddEvent filters by the start instant and preserves useful fields even
// when the price needs review. Pass only the sources of this particular row.
func (b *ImportBatch) AddEvent(event ExternalQuizEvent, source Source, others ...Source) {
	event.Sources = append([]Source{source}, others...)
	for _, s := range event.Sources {
		b.RecordSource(s)
	}
	if strings.TrimSpace(event.ExternalKey) == "" {
		event.ExternalKey = event.EventURL
	}
	if event.StartsAt.IsZero() {
		b.WarnEvent(event.ExternalKey, "missing start time")
		return
	}
	if event.StartsAt.Before(b.FromInclusive) || !event.StartsAt.Before(b.ToExclusive) {
		return
	}
	if strings.TrimSpace(event.ExternalKey) == "" || strings.TrimSpace(event.Title) == "" {
		b.WarnEvent(event.ExternalKey, "missing event identity or title")
		return
	}
	event.Provider = b.Provider
	event.TimeZone = b.City.TimeZone
	event.StartsAt = event.StartsAt.In(b.FromInclusive.Location())
	if !event.Price.normalize(false) {
		b.WarnPrice(event.ExternalKey, fmt.Sprintf("%s: invalid price", event.ExternalKey))
	}
	if event.Surcharge != nil {
		extra := *event.Surcharge
		if !extra.Price.normalize(true) {
			b.WarnPrice(event.ExternalKey, fmt.Sprintf("%s: invalid surcharge", event.ExternalKey))
		}
		event.Surcharge = &extra
	}
	b.Events = append(b.Events, event)
}

func (p *Price) normalize(extra bool) bool {
	if p.Unit == "" {
		p.Unit = "UNKNOWN"
	}
	if p.valid(extra) {
		return true
	}
	p.Unit, p.AmountKopecks = "UNKNOWN", nil
	return false
}

func (p Price) valid(extra bool) bool {
	amount := p.AmountKopecks
	if amount != nil && (*amount < 0 || *amount > 1<<53-1) {
		return false
	}
	switch p.Unit {
	case "UNKNOWN":
		return amount == nil || extra
	case "FREE":
		return !extra && amount != nil && *amount == 0
	case "PER_PERSON", "PER_TEAM":
		return amount != nil || extra
	default:
		return false
	}
}
