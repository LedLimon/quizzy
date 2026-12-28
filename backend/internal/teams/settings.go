package teams

import (
	"context"
	"errors"
	"maps"
	"math"
	"slices"
	"strings"
	"time"
	_ "time/tzdata"

	"github.com/jackc/pgx/v5"
)

type Reminders struct {
	LocalTime      *string `json:"localTime"`
	DayBefore      bool    `json:"dayBefore"`
	TwoHoursBefore bool    `json:"twoHoursBefore"`
}

type Defaults struct {
	MinToBook                  int       `json:"minToBook"`
	Capacity                   int       `json:"capacity"`
	WaitlistEnabled            bool      `json:"waitlistEnabled"`
	DeadlineMinutesBeforeStart *int      `json:"deadlineMinutesBeforeStart"`
	Reminders                  Reminders `json:"reminders"`
	ShowPrice                  bool      `json:"showPrice"`
	ShowAddress                bool      `json:"showAddress"`
}

type Settings struct {
	City               string   `json:"city"`
	TimeZone           string   `json:"timeZone"`
	Providers          []string `json:"providers"`
	FavoriteOrganizers []string `json:"favoriteOrganizers"`
	FavoriteLeagues    []string `json:"favoriteLeagues"`
	Defaults           Defaults `json:"defaults"`
	Version            int64    `json:"version"`
	Pin                Pin      `json:"pin"`
}

type Pin struct {
	Status           string     `json:"status"`
	CanPin           bool       `json:"canPin"`
	LastSuccessAt    *time.Time `json:"lastSuccessAt"`
	ScheduleRevision int64      `json:"scheduleRevision"`
	RenderedRevision *int64     `json:"renderedRevision"`
}

func validText(s string) bool { return strings.TrimSpace(s) != "" && !strings.ContainsRune(s, 0) }

// Defaults and reminders are complete replacements, including false and null.
func (f fields) defaults(d *Defaults) bool {
	var values, reminders fields
	if !f.take("defaults", &values) ||
		!values.take("minToBook", &d.MinToBook) || !values.take("capacity", &d.Capacity) ||
		!values.take("waitlistEnabled", &d.WaitlistEnabled) ||
		!values.nullable("deadlineMinutesBeforeStart", &d.DeadlineMinutesBeforeStart) ||
		!values.take("showPrice", &d.ShowPrice) || !values.take("showAddress", &d.ShowAddress) ||
		!values.take("reminders", &reminders) || len(values) != 0 ||
		!reminders.nullable("localTime", &d.Reminders.LocalTime) ||
		!reminders.take("dayBefore", &d.Reminders.DayBefore) ||
		!reminders.take("twoHoursBefore", &d.Reminders.TwoHoursBefore) || len(reminders) != 0 {
		return false
	}
	if d.MinToBook < 1 || d.Capacity < d.MinToBook || d.Capacity > math.MaxInt32 {
		return false
	}
	if n := d.DeadlineMinutesBeforeStart; n != nil && (*n < 1 || *n > int(math.MaxInt64/time.Minute)) {
		return false
	}
	if local := d.Reminders.LocalTime; local != nil {
		parsed, err := time.Parse("15:04", *local)
		if err != nil || parsed.Format("15:04") != *local {
			return false
		}
	}
	return true
}

func (s *Settings) patch(input fields) bool {
	for name := range input {
		switch name {
		case "city":
			if !input.take(name, &s.City) || !validText(s.City) {
				return false
			}
		case "timeZone":
			if !input.take(name, &s.TimeZone) || !validText(s.TimeZone) || s.TimeZone == "Local" {
				return false
			}
			if _, err := time.LoadLocation(s.TimeZone); err != nil {
				return false
			}
		case "providers":
			if !input.textList(name, &s.Providers) {
				return false
			}
		case "favoriteOrganizers":
			if !input.textList(name, &s.FavoriteOrganizers) {
				return false
			}
		case "favoriteLeagues":
			if !input.textList(name, &s.FavoriteLeagues) {
				return false
			}
		case "defaults":
			if !input.defaults(&s.Defaults) {
				return false
			}
		default:
			// Published games require separate, date-confirmed edits by game ID
			// and game version. Never accept a bulk update in a settings PATCH.
			return false
		}
	}
	return true
}

func (f fields) textList(name string, dst *[]string) bool {
	if !f.take(name, dst) {
		return false
	}
	for _, item := range *dst {
		if !validText(item) {
			return false
		}
	}
	return true
}

func preferences(ctx context.Context, tx pgx.Tx, teamID string) (Settings, error) {
	var s Settings
	d := &s.Defaults
	err := tx.QueryRow(ctx, `
		SELECT providers, favorite_organizers, favorite_leagues, version,
			min_to_book, capacity, waitlist_enabled, deadline_minutes_before_start,
			reminders, show_price, show_address
		FROM team_settings WHERE team_id = $1`, teamID).Scan(&s.Providers, &s.FavoriteOrganizers, &s.FavoriteLeagues, &s.Version,
		&d.MinToBook, &d.Capacity, &d.WaitlistEnabled, &d.DeadlineMinutesBeforeStart, &d.Reminders, &d.ShowPrice, &d.ShowAddress)
	if errors.Is(err, pgx.ErrNoRows) {
		// /setup and existing teams need no eager settings row.
		local := "12:00"
		return Settings{Providers: []string{}, FavoriteOrganizers: []string{}, FavoriteLeagues: []string{}, Version: 1,
			Defaults: Defaults{MinToBook: 4, Capacity: 8, WaitlistEnabled: true, ShowPrice: true, ShowAddress: true,
				Reminders: Reminders{LocalTime: &local}}}, nil
	}
	return s, err
}

func readSettings(ctx context.Context, tx pgx.Tx, teamID string) (Settings, error) {
	s, err := preferences(ctx, tx, teamID)
	if err != nil {
		return Settings{}, err
	}
	p := &s.Pin
	// A failed or pending refresh must not erase the last delivered revision.
	err = tx.QueryRow(ctx, `
		WITH jobs AS (
			SELECT status, created_at, updated_at,
				CASE WHEN payload->>'revision' ~ '^[0-9]{1,18}$'
					THEN (payload->>'revision')::bigint END AS revision
			FROM delivery_job WHERE team_id = $1 AND kind = 'REFRESH_PIN'
		)
		SELECT city, time_zone, bot_can_deliver, schedule_revision,
			coalesce((SELECT status FROM jobs WHERE revision = schedule_revision
				ORDER BY created_at DESC, updated_at DESC LIMIT 1), 'PENDING'),
			(SELECT max(updated_at) FROM jobs WHERE status = 'SENT'),
			(SELECT max(revision) FROM jobs WHERE status = 'SENT')
		FROM team WHERE id = $1`, teamID).Scan(&s.City, &s.TimeZone, &p.CanPin, &p.ScheduleRevision,
		&p.Status, &p.LastSuccessAt, &p.RenderedRevision)
	switch p.Status {
	case "SENT":
		p.Status = "DELIVERED"
	case "UNKNOWN", "FAILED":
	default:
		p.Status = "PENDING"
	}
	return s, err
}

func (m Manager) Settings(ctx context.Context, teamID string) (Settings, error) {
	var s Settings
	err := m.withTeam(ctx, teamID, ManageTeam, false, func(tx pgx.Tx, actor Membership) error {
		var err error
		s, err = readSettings(ctx, tx, actor.TeamID)
		return err
	})
	return s, err
}

func (m Manager) UpdateSettings(ctx context.Context, teamID string, cmd Command) (Settings, error) {
	return change(ctx, m, teamID, ManageTeam, "updateSettings", cmd, func(tx pgx.Tx, actor Membership, version int64, input fields) (Settings, error) {
		if len(input) == 0 || version == 0 {
			return Settings{}, ErrInvalid
		}
		names := slices.Sorted(maps.Keys(input))
		var disconnect bool
		if _, ok := input["disconnect"]; ok {
			if len(input) != 1 || !input.take("disconnect", &disconnect) || !disconnect {
				return Settings{}, ErrInvalid
			}
			if !actor.CanDisconnect {
				return Settings{}, ErrRoleRequired
			}
		}
		teamID := actor.TeamID
		s, err := readSettings(ctx, tx, teamID)
		if err != nil {
			return Settings{}, err
		}
		if s.Version != version {
			return Settings{}, ErrVersion
		}
		if !s.patch(input) {
			return Settings{}, ErrInvalid
		}
		action := "TEAM_SETTINGS_CHANGED"
		if disconnect {
			action = "TEAM_DISCONNECTED"
			s.Pin.CanPin = false
		}
		_, err = tx.Exec(ctx, `
			UPDATE team SET city = $2, time_zone = $3,
				status = CASE WHEN $4 THEN 'DISCONNECTED' ELSE status END,
				bot_can_deliver = bot_can_deliver AND NOT $4, version = version + 1, updated_at = now()
			WHERE id = $1`, teamID, s.City, s.TimeZone, disconnect)
		if err != nil {
			return Settings{}, err
		}
		s.Version++
		d := s.Defaults
		tag, err := tx.Exec(ctx, `
			INSERT INTO team_settings(team_id, providers, favorite_organizers, favorite_leagues,
				min_to_book, capacity, waitlist_enabled, deadline_minutes_before_start,
				reminders, show_price, show_address, version)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
			ON CONFLICT (team_id) DO UPDATE SET providers = excluded.providers,
				favorite_organizers = excluded.favorite_organizers, favorite_leagues = excluded.favorite_leagues,
				min_to_book = excluded.min_to_book, capacity = excluded.capacity, waitlist_enabled = excluded.waitlist_enabled,
				deadline_minutes_before_start = excluded.deadline_minutes_before_start, reminders = excluded.reminders,
				show_price = excluded.show_price, show_address = excluded.show_address,
				version = excluded.version, updated_at = now()
			WHERE team_settings.version = excluded.version - 1`,
			teamID, s.Providers, s.FavoriteOrganizers, s.FavoriteLeagues, d.MinToBook, d.Capacity, d.WaitlistEnabled,
			d.DeadlineMinutesBeforeStart, d.Reminders, d.ShowPrice, d.ShowAddress, s.Version)
		if err != nil {
			return Settings{}, err
		}
		if tag.RowsAffected() != 1 {
			return Settings{}, ErrVersion
		}
		return s, m.audit(ctx, tx, teamID, action, "team", teamID, map[string]any{"fields": names, "version": s.Version})
	})
}
