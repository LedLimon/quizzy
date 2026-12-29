package teams

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/jackc/pgx/v5"
)

type Venue struct {
	Name    string `json:"name"`
	Address string `json:"address"`
}

// Only reusable conditions of an in-person game belong in a new draft.
// In particular no booking, roster, notes, URLs or absolute dates cross over.
type SeriesGame struct {
	Title           string          `json:"title"`
	Organizer       string          `json:"organizer"`
	Icon            *string         `json:"icon,omitempty"`
	Series          string          `json:"series"`
	League          string          `json:"league"`
	Season          string          `json:"season"`
	StartTime       string          `json:"startTime"`
	DurationMinutes *int            `json:"durationMinutes"`
	Venue           Venue           `json:"venue"`
	Price           json.RawMessage `json:"price"`
	OrganizerLimit  *int            `json:"organizerLimit"`
	CaptainID       *string         `json:"captainId"`
	Defaults        Defaults        `json:"defaults"`
}

// Some older games have the edition in both the title and the number field.
func seriesTitle(title, number string) string {
	number = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(number), "#№"))
	if prefix, ok := strings.CutSuffix(strings.TrimSpace(title), number); ok && number != "" {
		prefix = strings.TrimSpace(prefix)
		if strings.HasSuffix(prefix, "#") || strings.HasSuffix(prefix, "№") {
			if base := strings.TrimSpace(strings.TrimRight(prefix, "#№")); base != "" {
				return base
			}
		}
	}
	return title
}

func (list *TemplateList) loadHistory(ctx context.Context, tx pgx.Tx, teamID string) error {
	// Use publication order even when the captain planned several weeks
	// ahead. Old games may predate the publication audit or the city column.
	rows, err := tx.Query(ctx, `
		SELECT g.title, coalesce(g.details->>'number',''), coalesce(g.details->>'organizer',''), coalesce(g.details->>'series',''),
			coalesce(g.details->>'league',''), coalesce(g.details->>'season',''), g.details->>'icon',
			to_char(g.starts_at AT TIME ZONE g.time_zone,'HH24:MI'),
			round(extract(epoch FROM g.ends_at-g.starts_at)/60)::int,
			g.details->>'venue', g.details->>'address', g.details->'price',
			g.organizer_limit, g.captain_id, g.min_to_book, g.capacity, g.waitlist_enabled,
			ceil(extract(epoch FROM g.starts_at-g.booking_deadline_at)/60)::int,
			g.reminders, g.show_price, g.show_address
		FROM game g JOIN team t ON t.id=g.team_id
		WHERE g.team_id=$1 AND g.status IN ('PUBLISHED','FINISHED','CANCELLED')
			AND (g.city=t.city OR g.city IS NULL)
			AND g.details->>'format'='OFFLINE' AND g.details->>'venue' IS NOT NULL
			AND g.details->>'address' IS NOT NULL AND jsonb_typeof(g.details->'price')='object'
		ORDER BY coalesce((SELECT max(a.created_at) FROM audit_log a
			WHERE a.team_id=g.team_id AND a.entity_type='GAME' AND a.entity_id=g.id
				AND a.action='GAME_PUBLISHED'), g.created_at) DESC, g.starts_at DESC, g.id`, teamID)
	if err != nil {
		return err
	}
	defer rows.Close()
	normalize := func(v string) string { return strings.ToLower(strings.Join(strings.Fields(v), " ")) }
	series := make(map[[3]string]bool)
	venues := make(map[Venue]bool)
	for rows.Next() {
		var game SeriesGame
		var number string
		d := &game.Defaults
		if err := rows.Scan(&game.Title, &number, &game.Organizer, &game.Series, &game.League, &game.Season, &game.Icon,
			&game.StartTime, &game.DurationMinutes, &game.Venue.Name, &game.Venue.Address, &game.Price,
			&game.OrganizerLimit, &game.CaptainID, &d.MinToBook, &d.Capacity, &d.WaitlistEnabled,
			&d.DeadlineMinutesBeforeStart, &d.Reminders, &d.ShowPrice, &d.ShowAddress); err != nil {
			return err
		}
		venue := Venue{normalize(game.Venue.Name), normalize(game.Venue.Address)}
		if !venues[venue] {
			list.Venues = append(list.Venues, game.Venue)
			venues[venue] = true
		}
		game.Title = seriesTitle(game.Title, number)
		key := [3]string{normalize(game.Organizer), normalize(game.Series), normalize(game.League)}
		if key[1] == "" && key[2] == "" {
			key[1] = normalize(game.Title)
		}
		if key[0] != "" && !series[key] {
			list.History = append(list.History, game)
			series[key] = true
		}
	}
	return rows.Err()
}
