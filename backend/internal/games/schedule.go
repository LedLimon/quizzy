package games

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/LedLimon/quizzy/backend/internal/delivery"
	"github.com/LedLimon/quizzy/backend/internal/roster"
	"github.com/LedLimon/quizzy/backend/internal/roster/availability"
	"github.com/LedLimon/quizzy/backend/internal/telegram"
)

// Read active names from the management snapshot or the transaction that
// owns the schedule revision, including any registrations it just created.
func scheduleLineups(ctx context.Context, tx pgx.Tx, teamID string, games []scheduledGame) (map[string]Lineup, error) {
	var available bool
	if err := tx.QueryRow(ctx, `SELECT to_regclass('registration') IS NOT NULL`).Scan(&available); err != nil {
		return nil, err
	}
	if !available {
		// During rollout the registration migration can follow publication.
		// Never silently render empty lists for games with recorded changes.
		for _, g := range games {
			if g.RosterVersion != 0 {
				return nil, fmt.Errorf("registration unavailable for nonempty roster history")
			}
		}
		return nil, nil
	}
	byGame := make(map[string]Lineup)
	var ids []string
	for _, g := range games {
		if g.snapshot != nil {
			byGame[g.ID] = g.snapshot.Lineup
		} else {
			ids = append(ids, g.ID)
		}
	}
	if len(ids) == 0 {
		return byGame, nil
	}
	rows, err := tx.Query(ctx, `
		SELECT r.game_id, r.status, r.id, r.member_id, coalesce(m.display_name, r.guest_name)
		FROM registration r LEFT JOIN team_member m ON m.team_id = r.team_id AND m.id = r.member_id
		WHERE r.team_id = $1 AND r.game_id = ANY($2::uuid[]) AND r.status IN ('MAIN', 'WAITLIST')
		ORDER BY r.game_id, r.queue_seq`, teamID, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, status string
		var p Participant
		if err := rows.Scan(&id, &status, &p.RegistrationID, &p.MemberID, &p.DisplayName); err != nil {
			return nil, err
		}
		lineup := byGame[id]
		if status == "MAIN" {
			lineup.Main = append(lineup.Main, p)
		} else {
			lineup.Waitlist = append(lineup.Waitlist, p)
		}
		byGame[id] = lineup
	}
	return byGame, rows.Err()
}

func renderSchedule(a actor, games []scheduledGame, lineups map[string]Lineup, schedule telegram.PinSchedule,
	now time.Time, format telegram.PinFormat, version string) (Preview, error) {
	p := Preview{TeamID: a.teamID, TeamName: a.teamName, PreviewVersion: version, Warnings: overlaps(games)}
	for _, g := range games {
		lineup := lineups[g.ID]
		if seat := g.creatorSeat; seat != nil {
			lineup.Main = append(lineup.Main, lineup.Waitlist[:seat.Promotions]...)
			lineup.Waitlist = lineup.Waitlist[seat.Promotions:]
			creator := Participant{MemberID: g.JoinCreatorID, DisplayName: seat.DisplayName}
			if seat.Status == "MAIN" {
				lineup.Main = append(lineup.Main, creator)
			} else {
				lineup.Waitlist = append(lineup.Waitlist, creator)
			}
		}
		g.preview = true
		game, pin := g.scheduleEntry(a, lineup, now)
		p.Games = append(p.Games, game)
		schedule.Games = append(schedule.Games, pin)
	}
	payload, err := telegram.Render(schedule, format)
	if err != nil {
		return Preview{}, err
	}
	asOf := now.UTC()
	p.AsOf, p.PinSize = &asOf, &payload.Size
	p.PinText, p.Compact = payload.PreviewText, payload.Compact
	p.PinCards = payload.Cards
	return p, nil
}

func (g scheduledGame) scheduleEntry(a actor, lineup Lineup, now time.Time) (Game, telegram.PinGame) {
	// Display the historical captain without restoring any revoked rights.
	// Authorization continues to use the current assignment in CaptainID.
	if snap := g.snapshot; snap != nil && !snap.FrozenAt.IsZero() {
		g.Captain, g.Conditions, a.teamName = snap.Captain, snap.Conditions, snap.TeamName
		g.BookingStatus, g.ConfirmedSeats, g.Capacity = snap.BookingStatus, snap.ConfirmedSeats, snap.Capacity
	}
	game := g.detail(a).Game
	future := !g.Frozen && g.StartsAt.After(now)
	open := future && (g.Status == "PUBLISHED" || g.preview) && g.BookingStatus != "DECLINED"
	game.Roster = availability.New(game.Roster.Capacity, len(lineup.Main), len(lineup.Waitlist), open, g.WaitlistEnabled)
	game.Estimate = EstimatePrice(g.Price, game.Roster.MainCount)
	game.BookingAtRisk = g.BookingStatus == "NOT_REQUESTED" && g.BookingDeadlineAt != nil && !g.BookingDeadlineAt.After(now)
	join := game.Roster.AvailableSeats > 0 || game.Roster.CanWaitlist
	if g.Status == "PUBLISHED" {
		game.Actions.CanCancel = game.Actions.CanManage && g.end().After(now)
		game.Actions.CanRemind = game.Actions.CanManage && open
		game.Actions.CanJoin = join
	}
	// The shared button stays available to waitlisted players until kickoff.
	pin := telegram.PinGame{
		TimeZone: g.TimeZone,
		ID:       g.ID, Title: g.Title, StartsAt: g.StartsAt, EndsAt: g.end(), Capacity: game.Roster.Capacity, ReserveEnabled: g.WaitlistEnabled,
		AvailableSeats: game.Roster.AvailableSeats, CanJoin: join, CanLeave: future,
		Status: pinStatus(game, future), Details: g.pinDetails(),
	}
	if g.Organizer != nil {
		pin.Organizer = *g.Organizer
	}
	if g.Icon != nil {
		pin.Icon = *g.Icon
	}
	if g.City != nil {
		pin.City = *g.City
	}
	if g.Number != nil {
		pin.Title = editionTitle(g.Title, *g.Number)
	}
	names := func(players []Participant, status string) []string {
		names := make([]string, len(players))
		for i, p := range players {
			names[i] = p.DisplayName
			if p.MemberID == nil {
				names[i] += " · легионер"
			}
			if p.RegistrationID != "" && p.MemberID != nil && *p.MemberID == a.memberID {
				var position *int
				if status == "WAITLIST" {
					position = new(i + 1)
				}
				game.MyRegistration, _ = json.Marshal(map[string]any{"registrationId": p.RegistrationID, "status": status, "position": position})
				game.Actions.CanJoin = false
				game.Actions.CanLeave = !g.Frozen && g.Status == "PUBLISHED" && roster.CanLeave(status, g.StartsAt.Sub(now))
				game.Actions.WarnBeforeLeave = game.Actions.CanLeave && status == "MAIN" && g.BookingStatus == "CONFIRMED"
			}
		}
		return names
	}
	pin.Main = names(lineup.Main, "MAIN")
	pin.Reserve = names(lineup.Waitlist, "WAITLIST")
	return game, pin
}

// Match the Mini App's editionTitle. Imported titles may already end with
// either number marker, and a partial match (№1 in №10) is not an edition.
func editionTitle(title, number string) string {
	number = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(number), "#№"))
	if number == "" {
		return title
	}
	if prefix, ok := strings.CutSuffix(strings.TrimSpace(title), number); ok {
		prefix = strings.TrimSpace(prefix)
		if strings.HasSuffix(prefix, "#") || strings.HasSuffix(prefix, "№") {
			return title
		}
	}
	return title + " №" + number
}

func pinStatus(g Game, future bool) string {
	switch {
	case !future:
		return "▶️ Игра идёт"
	case g.BookingStatus == "DECLINED":
		return "⛔ В брони отказано, запись приостановлена"
	case g.BookingStatus == "CONFIRMED":
		return "✅ Бронь подтверждена"
	case g.BookingStatus == "REQUESTED":
		return "⏳ Ждём ответа по брони"
	case g.BookingAtRisk:
		return "⚠️ Бронь под вопросом"
	default:
		return ""
	}
}

func (g scheduledGame) pinDetails() []string {
	var details []string
	if g.Format == "ONLINE" {
		details = append(details, "💻 Онлайн")
	} else {
		var place []string
		if g.Venue != nil {
			place = append(place, *g.Venue)
		}
		if g.ShowAddress && g.Address != nil {
			place = append(place, *g.Address)
		}
		if len(place) > 0 {
			details = append(details, "📍 "+strings.Join(place, " · "))
		}
	}
	if g.ShowPrice {
		details = append(details, "🎟️ "+delivery.PriceLabel(g.Price.Unit, g.Price.AmountKopecks))
		if extra := g.Price.Extra; extra != nil {
			details = append(details, "🍽️ "+extra.Description+" "+delivery.PriceLabel(extra.Unit, extra.AmountKopecks))
		}
	}
	if g.Captain != nil {
		details = append(details, "👤 Капитан "+g.Captain.DisplayName)
	}
	return details
}
