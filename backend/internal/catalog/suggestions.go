package catalog

import (
	"cmp"
	"context"
	"encoding/json"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

type Filters struct {
	From, To                       *time.Time
	City, Provider, League, Format string
}

type Suggestions struct {
	Items   []Suggestion  `json:"items"`
	Sources []SourceState `json:"sources"`
}

type Suggestion struct {
	ID             string         `json:"catalogEventId"`
	Version        int64          `json:"version"`
	Conditions     map[string]any `json:"conditions"`
	TimeZone       string         `json:"timeZone"`
	SourceURLs     []string       `json:"sourceUrls"`
	Favorite       bool           `json:"favorite"`
	SelectedGameID *string        `json:"selectedGameId"`
	Status         string         `json:"status"`
	Warnings       []string       `json:"warnings"`
}

type SourceState struct {
	Provider      string     `json:"provider"`
	Status        string     `json:"status"`
	LastSuccessAt *time.Time `json:"lastSuccessAt"`
	Warnings      []string   `json:"warnings"`
}

func optional(v string) *string {
	if strings.TrimSpace(v) == "" {
		return nil
	}
	return &v
}

func link(s string) *string {
	u, err := url.Parse(s)
	if err != nil || !strings.HasPrefix(s, "https://") || u.Hostname() == "" || u.User != nil || strings.ContainsAny(s, " \\") {
		return nil
	}
	return &s
}

// Project only public game facts. Import metadata and registration links
// must never become game settings or online joining instructions.
func (e ExternalQuizEvent) conditions() map[string]any {
	var extra map[string]any
	if x := e.Surcharge; x != nil {
		extra = map[string]any{"kind": x.Kind, "unit": cmp.Or(x.Unit, "UNKNOWN"), "amountKopecks": x.AmountKopecks,
			"description": cmp.Or(x.SourceText, "Доплата организатора")}
	}
	var end *time.Time
	if e.EndsAt != nil {
		end = new(e.EndsAt.UTC())
	}
	return map[string]any{"title": e.Title, "organizer": optional(e.Organizer), "series": optional(e.Series),
		"league": optional(e.League), "number": optional(e.Number), "season": optional(e.Season),
		"startsAt": e.StartsAt.UTC(), "endsAt": end, "format": cmp.Or(e.Format, "UNKNOWN"),
		"venue": optional(e.Venue), "address": optional(e.Address), "instructions": nil,
		"price": map[string]any{"unit": cmp.Or(e.Price.Unit, "UNKNOWN"), "amountKopecks": e.Price.AmountKopecks,
			"extra": extra, "sourceText": optional(e.Price.SourceText)},
		"organizerLimit": e.MaxPlayers, "organizerUrl": link(e.EventURL)}
}

// An empty provider preference includes every feed. A merged card matches
// any of its sources but still uses the direct organizer's canonical facts.
const visible = `EXISTS (SELECT FROM source_event s WHERE s.catalog_event_id=c.id
 AND (cardinality($2::text[])=0 OR s.provider=ANY($2)) AND ($3='' OR s.provider=$3))`

const similarCards = `ARRAY(
	SELECT concat_ws(' · ', other.data->>'Title', nullif(other.data->>'Venue',''),
		to_char(other.starts_at AT TIME ZONE other.time_zone, 'DD.MM.YYYY HH24:MI'), other.time_zone)
	FROM catalog_event other WHERE other.id=ANY(c.ambiguous_with) ORDER BY other.id)`

// Use the same source as refresh, even when a team filtered by an aggregator.
const preferredSource = ` CROSS JOIN LATERAL (
	SELECT stale_at,review_reason FROM source_event WHERE catalog_event_id=c.id
	ORDER BY direct DESC,provider LIMIT 1) preferred `

const reviewColumns = `c.status,c.missing,c.conflicting,` + similarCards + `,
	c.stale,preferred.stale_at,preferred.review_reason`

type cardReview struct {
	status, reason              string
	missing, conflicting, stale bool
	ambiguous                   []string
	staleAt                     time.Time
}

func (r cardReview) availability(start, now time.Time) (string, []string) {
	warnings := []string{}
	if !start.After(now) {
		warnings = append(warnings, "Время начала игры уже прошло.")
	}
	switch r.reason {
	case "SCHEDULE":
		warnings = append(warnings, "Не удалось распознать афишу. Показаны сохранённые данные.")
	case "PRICE":
		warnings = append(warnings, "Не удалось подтвердить цену игры.")
	case "DETAILS":
		warnings = append(warnings, "Не удалось подтвердить условия этой игры в афише.")
	case "UNVERIFIED":
		warnings = append(warnings, "Игра сохранена из неполной афиши. Условия не проверены.")
	}
	if r.stale || !r.staleAt.After(now) {
		warnings = append(warnings, "Данные устарели.")
	}
	if r.missing {
		warnings = append(warnings, "Игра пропала из афиши.")
	}
	for _, other := range r.ambiguous {
		warnings = append(warnings, "Возможное совпадение с другой игрой: "+other)
	}
	if r.conflicting {
		warnings = append(warnings, "Источники расходятся в условиях игры.")
	}
	if r.status == "ACTIVE" && len(warnings) > 0 {
		r.status = "CHECK_REQUIRED"
	}
	return r.status, warnings
}

type seriesKey struct {
	organizer, series, league, title string
}

type publicationHistory struct {
	events map[string]bool
	series map[seriesKey]bool
}

// Different editions share a series or league, even when the title includes
// the game number. Without either field, only match the same title.
func seriesOf(organizer, series, league, title string) seriesKey {
	k := seriesKey{organizer: normalized(organizer), series: normalized(series), league: normalized(league)}
	if k.series == "" && k.league == "" {
		k.title = normalized(title)
	}
	return k
}

func publishedFavorites(ctx context.Context, tx pgx.Tx, team string) (publicationHistory, error) {
	// Both terminal states can only be reached from PUBLISHED. Booking and
	// attendance are independent of the team's decision to publish a game.
	rows, err := tx.Query(ctx, `SELECT catalog_event_id, coalesce(details->>'organizer',''),
 coalesce(details->>'series',''), coalesce(details->>'league',''), title FROM game
 WHERE team_id=$1 AND status IN ('PUBLISHED','FINISHED','CANCELLED')`, team)
	if err != nil {
		return publicationHistory{}, err
	}
	history := publicationHistory{events: make(map[string]bool), series: make(map[seriesKey]bool)}
	var eventID *string
	var organizer, series, league, title string
	_, err = pgx.ForEachRow(rows, []any{&eventID, &organizer, &series, &league, &title}, func() error {
		if eventID != nil {
			history.events[*eventID] = true
		}
		key := seriesOf(organizer, series, league, title)
		if key.organizer != "" {
			history.series[key] = true
		}
		return nil
	})
	return history, err
}

func List(ctx context.Context, tx pgx.Tx, team string, f Filters, now time.Time) (Suggestions, error) {
	var result Suggestions
	var city string
	var providers, organizers, leagues []string
	err := tx.QueryRow(ctx, `SELECT t.city,coalesce(s.providers,'{}'),s.favorite_organizers,s.favorite_leagues
 FROM team t LEFT JOIN team_settings s ON s.team_id=t.id WHERE t.id=$1`, team).
		Scan(&city, &providers, &organizers, &leagues)
	if err != nil {
		return result, err
	}
	city = cmp.Or(strings.TrimSpace(f.City), city)
	rows, err := tx.Query(ctx, `SELECT DISTINCT ON (provider) provider,status,warnings,
 max(finished_at) FILTER(WHERE status='OK') OVER(PARTITION BY provider)
 FROM import_run WHERE city=$1 AND (cardinality($2::text[])=0 OR provider=ANY($2))
 AND ($3='' OR provider=$3) AND status<>'RUNNING' ORDER BY provider,started_at DESC`, city, providers, f.Provider)
	if err != nil {
		return result, err
	}
	result.Sources, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (SourceState, error) {
		var s SourceState
		if err := row.Scan(&s.Provider, &s.Status, &s.Warnings, &s.LastSuccessAt); err != nil {
			return s, err
		}
		switch s.Status {
		case "EMPTY":
			s.Status = "PARTIAL"
			s.Warnings = append(s.Warnings, "Афиша пуста. Сохранены предыдущие данные.")
		case "STALE":
			s.Status = "FAILED"
			s.Warnings = append(s.Warnings, "Афиша устарела.")
		case "FAILED":
			s.Warnings = []string{"Не удалось обновить афишу."}
		}
		return s, nil
	})
	if err != nil {
		return result, err
	}
	published, err := publishedFavorites(ctx, tx, team)
	if err != nil {
		return result, err
	}
	rows, err = tx.Query(ctx, `SELECT c.id,c.version,c.time_zone,c.data,`+reviewColumns+`,
 g.id, ARRAY(SELECT DISTINCT u FROM source_event s CROSS JOIN LATERAL
 (SELECT s.data->>'EventURL' u UNION ALL SELECT s.data->>'RegistrationURL'
 UNION ALL SELECT src->>'URL' FROM jsonb_array_elements(s.sources) src) urls
 WHERE s.catalog_event_id=c.id AND u IS NOT NULL ORDER BY u),
 EXISTS(SELECT FROM quiz_template q WHERE q.team_id=$1 AND q.favorite AND `+templateMatch+`)
 FROM catalog_event c `+preferredSource+` LEFT JOIN game g ON g.catalog_event_id=c.id AND g.team_id=$1 AND g.status IN ('DRAFT','PUBLISHED')
 WHERE c.city=$4 AND c.starts_at >= $5 AND c.starts_at < $6 AND `+visible+`
 ORDER BY c.starts_at,c.id`, team, providers, f.Provider, city, f.From, f.To)
	if err != nil {
		return result, err
	}
	defer rows.Close()
	result.Items = []Suggestion{}
	matches := func(list []string, value string) bool {
		return slices.ContainsFunc(list, func(item string) bool { return normalized(item) == normalized(value) })
	}
	for rows.Next() {
		var item Suggestion
		var e ExternalQuizEvent
		var r cardReview
		var urls []string
		if err := rows.Scan(&item.ID, &item.Version, &item.TimeZone, &e,
			&r.status, &r.missing, &r.conflicting, &r.ambiguous, &r.stale, &r.staleAt, &r.reason,
			&item.SelectedGameID, &urls, &item.Favorite); err != nil {
			return result, err
		}
		if f.League != "" && normalized(e.League) != normalized(f.League) || f.Format != "" && e.Format != f.Format {
			continue
		}
		item.SourceURLs = []string{}
		for _, u := range urls {
			if link(u) != nil {
				item.SourceURLs = append(item.SourceURLs, u)
			}
		}
		item.Favorite = item.Favorite || published.events[item.ID] ||
			published.series[seriesOf(e.Organizer, e.Series, e.League, e.Title)] ||
			matches(organizers, e.Organizer) || matches(leagues, e.League)
		item.Conditions = e.conditions()
		item.Status, item.Warnings = r.availability(e.StartsAt, now)
		result.Items = append(result.Items, item)
	}
	slices.SortStableFunc(result.Items, func(a, b Suggestion) int {
		if a.Favorite == b.Favorite {
			return 0
		}
		if a.Favorite {
			return -1
		}
		return 1
	})
	return result, rows.Err()
}

const templateMatch = `q.organizer=c.data->>'Organizer' AND q.series=c.data->>'Series'
 AND (q.league IS NULL OR q.league=c.data->>'League')`

type Selection struct {
	ID, City, Zone, Status string
	Warnings               []string
	Version                int64
	Data                   ExternalQuizEvent
	TemplateKey            *string
}

func Select(ctx context.Context, tx pgx.Tx, team, id string, now time.Time) (Selection, error) {
	var s Selection
	var r cardReview
	err := tx.QueryRow(ctx, `SELECT c.id,c.city,c.time_zone,c.version,c.data,`+reviewColumns+`,
 (SELECT q.key FROM quiz_template q WHERE q.team_id=$1 AND `+templateMatch+`
 ORDER BY q.league NULLS LAST,q.key LIMIT 1)
 FROM catalog_event c `+preferredSource+` WHERE c.id=$2 AND EXISTS(SELECT FROM source_event se
 LEFT JOIN team_settings ts ON ts.team_id=$1 WHERE se.catalog_event_id=c.id
 AND (coalesce(cardinality(ts.providers),0)=0 OR se.provider=ANY(ts.providers)))
 FOR SHARE OF c`, team, id).Scan(&s.ID, &s.City, &s.Zone, &s.Version, &s.Data,
		&r.status, &r.missing, &r.conflicting, &r.ambiguous, &r.stale, &r.staleAt, &r.reason, &s.TemplateKey)
	if err != nil {
		return Selection{}, err
	}
	s.Status, s.Warnings = r.availability(s.Data.StartsAt, now)
	return s, nil
}

func (s Selection) Fields() (json.RawMessage, error) { return json.Marshal(s.Data.conditions()) }
