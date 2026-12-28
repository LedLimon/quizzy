package games

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/LedLimon/quizzy/backend/internal/teams"
)

func newDraft(ctx context.Context, tx pgx.Tx, a actor, templateKey *string) (draft, defaults, error) {
	localTime := "12:00"
	settings := defaults{
		MinToBook: 4, Capacity: 8, WaitlistEnabled: true, ShowPrice: true, ShowAddress: true,
		Reminders: Reminders{LocalTime: &localTime},
	}
	var saved defaults
	err := tx.QueryRow(ctx, `
		SELECT min_to_book, capacity, waitlist_enabled, deadline_minutes_before_start, reminders,
			show_price, show_address
		FROM team_settings WHERE team_id = $1`, a.teamID).Scan(&saved.MinToBook, &saved.Capacity,
		&saved.WaitlistEnabled, &saved.DeadlineMinutesBeforeStart, &saved.Reminders, &saved.ShowPrice, &saved.ShowAddress)
	if err == nil {
		settings = saved
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return draft{}, defaults{}, err
	}
	d := draft{TeamID: a.teamID, TimeZone: a.timeZone}
	d.CaptainID = &a.memberID
	d.Format = "UNKNOWN"
	d.Price.Unit = "UNKNOWN"
	if templateKey != nil {
		var raw []byte
		err := tx.QueryRow(ctx, `
			SELECT organizer, series, league, captain_id, defaults
			FROM quiz_template WHERE team_id = $1 AND key = $2`, d.TeamID, *templateKey).
			Scan(&d.Organizer, &d.Series, &d.League, &d.CaptainID, &raw)
		if errors.Is(err, pgx.ErrNoRows) {
			return draft{}, defaults{}, teams.ErrNotFound
		}
		if err != nil {
			return draft{}, defaults{}, err
		}
		if err := json.Unmarshal(raw, &settings); err != nil {
			return draft{}, defaults{}, err
		}
	}
	d.MinToBook, d.Capacity, d.WaitlistEnabled = settings.MinToBook, settings.Capacity, settings.WaitlistEnabled
	d.Reminders = settings.Reminders
	d.ShowPrice, d.ShowAddress = settings.ShowPrice, settings.ShowAddress
	return d, settings, nil
}

const draftColumns = `g.id, g.title, g.starts_at, g.ends_at, g.time_zone, g.city, g.details, g.organizer_limit,
	g.limit_correction_reason, g.captain_id, g.note, g.min_to_book, g.capacity, g.waitlist_enabled,
	g.reminders, g.booking_deadline_at, g.status, g.booking_status, g.version, g.roster_version, g.timing_version`

func (d *draft) scanFields() []any {
	return []any{&d.ID, &d.Title, &d.StartsAt, &d.EndsAt, &d.TimeZone, &d.City, &d.Description, &d.OrganizerLimit,
		&d.LimitCorrectionReason, &d.CaptainID, &d.Note, &d.MinToBook, &d.Capacity, &d.WaitlistEnabled,
		&d.Reminders, &d.BookingDeadlineAt, &d.Status, &d.BookingStatus, &d.Version, &d.RosterVersion, &d.TimingVersion}
}

func (d *draft) normalizeInstants() {
	d.StartsAt = d.StartsAt.UTC()
	d.EndsAt = utc(d.EndsAt)
	d.BookingDeadlineAt = utc(d.BookingDeadlineAt)
}

func readDraft(ctx context.Context, tx pgx.Tx, teamID, gameID string, write bool) (draft, error) {
	if !validID(gameID) {
		return draft{}, teams.ErrNotFound
	}
	lock := " FOR SHARE"
	if write {
		lock = " FOR UPDATE"
	}
	d := draft{TeamID: teamID}
	err := tx.QueryRow(ctx, `SELECT `+draftColumns+`, g.confirmed_seats, g.roster_frozen_at IS NOT NULL,
		g.show_price, g.show_address FROM game g WHERE g.team_id = $1 AND g.id = $2`+lock, teamID, gameID).
		Scan(append(d.scanFields(), &d.ConfirmedSeats, &d.Frozen, &d.ShowPrice, &d.ShowAddress)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return draft{}, teams.ErrNotFound
	}
	d.normalizeInstants()
	return d, err
}

func listManagedGames(ctx context.Context, tx pgx.Tx, a actor, from, to *time.Time, now time.Time) ([]Game, error) {
	rows, err := tx.Query(ctx, `SELECT `+draftColumns+`, m.id, m.display_name, g.confirmed_seats
		FROM game g LEFT JOIN team_member m ON m.team_id = g.team_id AND m.id = g.captain_id AND m.active
		WHERE g.team_id = $1 AND g.status IN ('DRAFT','PUBLISHED')
			AND ($2::timestamptz IS NULL OR g.starts_at >= $2)
			AND ($3::timestamptz IS NULL OR g.starts_at < $3)
		ORDER BY g.starts_at, g.id FOR SHARE OF g`, a.teamID, from, to)
	if err != nil {
		return nil, err
	}
	entries, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (scheduledGame, error) {
		d := scheduledGame{draft: draft{TeamID: a.teamID}}
		var memberID, name *string
		if err := row.Scan(append(d.scanFields(), &memberID, &name, &d.confirmedSeats)...); err != nil {
			return scheduledGame{}, err
		}
		d.normalizeInstants()
		if memberID != nil {
			d.Captain = &Person{MemberID: *memberID, DisplayName: *name}
		}
		return d, nil
	})
	if err != nil {
		return nil, err
	}
	lineups, err := scheduleLineups(ctx, tx, a.teamID, entries)
	if err != nil {
		return nil, err
	}
	items := make([]Game, 0, len(entries))
	for _, entry := range entries {
		game, _ := entry.scheduleEntry(a, lineups[entry.ID], now)
		items = append(items, game)
	}
	return items, nil
}

func (d *draft) loadCaptain(ctx context.Context, tx pgx.Tx, required bool) error {
	if d.CaptainID == nil {
		return nil
	}
	var person Person
	err := tx.QueryRow(ctx, `
		SELECT id, display_name FROM team_member
		WHERE team_id = $1 AND id = $2 AND active FOR SHARE`, d.TeamID, *d.CaptainID).
		Scan(&person.MemberID, &person.DisplayName)
	if errors.Is(err, pgx.ErrNoRows) {
		if required {
			return invalidField("fields.captainId", "Капитан должен быть активным участником команды")
		}
		return nil
	}
	if err == nil {
		d.Captain = &person
		d.CaptainID = &person.MemberID
	}
	return err
}

func (d *draft) insert(ctx context.Context, tx pgx.Tx) error {
	return tx.QueryRow(ctx, `
		INSERT INTO game(team_id, captain_id, join_creator_id, title, starts_at, ends_at, time_zone,
			details, organizer_limit, limit_correction_reason, note, min_to_book, capacity,
			waitlist_enabled, reminders, booking_deadline_at, show_price, show_address, city)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18,
			(SELECT city FROM team WHERE id = $1))
		RETURNING id, status, booking_status, version, roster_version, timing_version, city`,
		d.TeamID, d.CaptainID, d.JoinCreatorID, d.Title, d.StartsAt, d.EndsAt, d.TimeZone,
		d.Description, d.OrganizerLimit, d.LimitCorrectionReason, d.Note, d.MinToBook, d.Capacity,
		d.WaitlistEnabled, d.Reminders, d.BookingDeadlineAt, d.ShowPrice, d.ShowAddress).
		Scan(&d.ID, &d.Status, &d.BookingStatus, &d.Version, &d.RosterVersion, &d.TimingVersion, &d.City)
}

func (d *draft) update(ctx context.Context, tx pgx.Tx, timingChanged bool) error {
	return tx.QueryRow(ctx, `
		UPDATE game SET captain_id = $3, title = $4, starts_at = $5, ends_at = $6, details = $7,
			organizer_limit = $8, limit_correction_reason = $9, note = $10,
			min_to_book = $11, capacity = $12, waitlist_enabled = $13, reminders = $14,
			booking_deadline_at = $15, show_price = $17, show_address = $18, version = version + 1,
			timing_version = timing_version + CASE WHEN $16::boolean THEN 1 ELSE 0 END,
			updated_at = now()
		WHERE team_id = $1 AND id = $2
		RETURNING version, timing_version`,
		d.TeamID, d.ID, d.CaptainID, d.Title, d.StartsAt, d.EndsAt, d.Description, d.OrganizerLimit,
		d.LimitCorrectionReason, d.Note, d.MinToBook, d.Capacity, d.WaitlistEnabled, d.Reminders,
		d.BookingDeadlineAt, timingChanged, d.ShowPrice, d.ShowAddress).Scan(&d.Version, &d.TimingVersion)
}
