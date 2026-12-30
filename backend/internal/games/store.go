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
	d.BookingStatus = "NOT_REQUESTED"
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

const inactiveCreator = `g.status='DRAFT' AND EXISTS (
	SELECT FROM team_member creator
	WHERE creator.team_id=g.team_id AND creator.id=g.join_creator_id AND NOT creator.active)`

const draftColumns = `g.id, g.title, g.starts_at, g.ends_at, g.time_zone, g.city, g.details, g.organizer_limit,
	g.limit_correction_reason, captain.id, g.note, g.min_to_book, g.capacity, g.waitlist_enabled,
	g.reminders, g.booking_deadline_at, g.status, g.booking_status, g.version, g.roster_version, g.timing_version,
	g.roster_snapshot,g.catalog_event_id`

// Do not lock other games when building the schedule. Lock only the member
// whose assignment is being checked, through publication or edit.
const lockedCaptain = `LEFT JOIN LATERAL (
	SELECT m.id, m.display_name FROM team_member m
	WHERE m.team_id = g.team_id AND m.id = g.captain_id AND current_captain(g, m) FOR SHARE OF m
) captain ON true`

func (d *draft) scanFields() []any {
	return []any{&d.ID, &d.Title, &d.StartsAt, &d.EndsAt, &d.TimeZone, &d.City, &d.Description, &d.OrganizerLimit,
		&d.LimitCorrectionReason, &d.CaptainID, &d.Note, &d.MinToBook, &d.Capacity, &d.WaitlistEnabled,
		&d.Reminders, &d.BookingDeadlineAt, &d.Status, &d.BookingStatus, &d.Version, &d.RosterVersion, &d.TimingVersion,
		&d.snapshot, &d.CatalogEventID}
}

func (d *draft) normalizeInstants() {
	d.Frozen = d.snapshot != nil
	d.StartsAt = d.StartsAt.UTC()
	d.EndsAt = utc(d.EndsAt)
	d.BookingDeadlineAt = utc(d.BookingDeadlineAt)
}

func readDraft(ctx context.Context, tx pgx.Tx, teamID, gameID string) (draft, error) {
	if !validID(gameID) {
		return draft{}, teams.ErrNotFound
	}
	d := draft{TeamID: teamID}
	err := tx.QueryRow(ctx, `SELECT `+draftColumns+`, g.confirmed_seats,
		g.show_price, g.show_address, g.captain_id, g.prebooked AND NOT g.prebooking_checked FROM game g `+lockedCaptain+`
		WHERE g.team_id = $1 AND g.id = $2`, teamID, gameID).
		Scan(append(d.scanFields(), &d.ConfirmedSeats, &d.ShowPrice, &d.ShowAddress, &d.storedCaptainID, &d.awaitingPrebookingCheck)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return draft{}, teams.ErrNotFound
	}
	d.normalizeInstants()
	return d, err
}

func listManagedGames(ctx context.Context, tx pgx.Tx, a actor, from, to *time.Time, now time.Time) ([]Game, error) {
	rows, err := tx.Query(ctx, `SELECT `+draftColumns+`, captain.display_name, g.confirmed_seats
		FROM game g LEFT JOIN team_member captain ON captain.team_id = g.team_id
			AND captain.id = g.captain_id AND current_captain(g, captain)
		WHERE g.team_id = $1 AND g.status IN ('DRAFT','PUBLISHED')
			AND ($2::timestamptz IS NULL OR g.starts_at >= $2)
			AND ($3::timestamptz IS NULL OR g.starts_at < $3)
		ORDER BY g.starts_at, g.id`, a.teamID, from, to)
	if err != nil {
		return nil, err
	}
	entries, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (scheduledGame, error) {
		d := scheduledGame{draft: draft{TeamID: a.teamID}}
		var name *string
		if err := row.Scan(append(d.scanFields(), &name, &d.ConfirmedSeats)...); err != nil {
			return scheduledGame{}, err
		}
		d.normalizeInstants()
		if d.CaptainID != nil {
			d.Captain = &Person{MemberID: *d.CaptainID, DisplayName: *name}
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
		SELECT id, display_name, version FROM team_member
		WHERE team_id = $1 AND id = $2 AND active FOR SHARE`, d.TeamID, *d.CaptainID).
		Scan(&person.MemberID, &person.DisplayName, &d.captainMemberVersion)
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

func (d *draft) insert(ctx context.Context, tx pgx.Tx, assignedAt time.Time) error {
	return tx.QueryRow(ctx, `
		INSERT INTO game(team_id, captain_id, join_creator_id, title, starts_at, ends_at, time_zone,
			details, organizer_limit, limit_correction_reason, note, min_to_book, capacity,
			waitlist_enabled, reminders, booking_deadline_at, show_price, show_address, city,
			captain_member_version, captain_assigned_at,catalog_event_id)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18,
			coalesce($21,(SELECT city FROM team WHERE id = $1)), $19, $20,$22)
		ON CONFLICT (team_id,catalog_event_id) WHERE catalog_event_id IS NOT NULL AND status IN ('DRAFT','PUBLISHED') DO NOTHING
		RETURNING id, status, version, roster_version, timing_version, city`,
		d.TeamID, d.CaptainID, d.JoinCreatorID, d.Title, d.StartsAt, d.EndsAt, d.TimeZone,
		d.Description, d.OrganizerLimit, d.LimitCorrectionReason, d.Note, d.MinToBook, d.Capacity,
		d.WaitlistEnabled, d.Reminders, d.BookingDeadlineAt, d.ShowPrice, d.ShowAddress, d.captainMemberVersion, assignedAt, d.City, d.CatalogEventID).
		Scan(&d.ID, &d.Status, &d.Version, &d.RosterVersion, &d.TimingVersion, &d.City)
}

// Draft changes share the game's transaction and version. Do not reconcile
// the roster or open captain tasks before the first publication.
func (d draft) saveDraftBooking(ctx context.Context, tx pgx.Tx, a actor, now time.Time) error {
	_, err := tx.Exec(ctx, `UPDATE game SET booking_status=$3, confirmed_seats=$4,
		prebooked=($3='CONFIRMED'), booking_updated_by=$5, booking_updated_at=$6
		WHERE team_id=$1 AND id=$2 AND status='DRAFT'`, d.TeamID, d.ID, d.BookingStatus, d.ConfirmedSeats, a.memberID, now)
	return err
}

func (d *draft) update(ctx context.Context, tx pgx.Tx, timingChanged bool, assignedAt *time.Time) error {
	return tx.QueryRow(ctx, `
		UPDATE game SET captain_id = CASE WHEN $19::timestamptz IS NULL THEN captain_id ELSE $3 END,
			captain_member_version = CASE WHEN $19 IS NULL THEN captain_member_version ELSE $20 END,
			captain_assigned_at = coalesce($19, captain_assigned_at),
			join_creator_id = CASE WHEN $21 THEN NULL ELSE join_creator_id END,
			title = $4, starts_at = $5, ends_at = $6, details = $7,
			prebooking_checked = prebooking_checked AND starts_at=$5,
			organizer_limit = $8, limit_correction_reason = $9, note = $10,
			min_to_book = $11, capacity = $12, waitlist_enabled = $13, reminders = $14,
			booking_deadline_at = $15, show_price = $17, show_address = $18, version = version + 1,
			timing_version = timing_version + CASE WHEN $16::boolean THEN 1 ELSE 0 END,
			updated_at = now()
		WHERE team_id = $1 AND id = $2
		RETURNING version, timing_version, prebooked AND NOT prebooking_checked`,
		d.TeamID, d.ID, d.CaptainID, d.Title, d.StartsAt, d.EndsAt, d.Description, d.OrganizerLimit,
		d.LimitCorrectionReason, d.Note, d.MinToBook, d.Capacity, d.WaitlistEnabled, d.Reminders,
		d.BookingDeadlineAt, timingChanged, d.ShowPrice, d.ShowAddress, assignedAt, d.captainMemberVersion, d.clearInactiveCreator).
		Scan(&d.Version, &d.TimingVersion, &d.awaitingPrebookingCheck)
}
