package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/LedLimon/quizzy/backend/internal/roster/availability"
)

type gameEvent struct {
	RuleID                 string
	TimingVersion, Version int64
	CancelledBy            string
	Previous, Current      map[string]json.RawMessage
	ScheduledAt            time.Time
}

type gameNotice struct {
	title, booking, key, zone, reason, cancelledBy string
	start                                          time.Time
	deadline                                       *time.Time
	availableSeats                                 int
	showPrice, showAddress                         bool
	details                                        map[string]json.RawMessage
}

// Called under the game's share lock from start, immediately before committing
// SENDING. No names, Telegram IDs or destinations come from the job payload.
func (n *notification) renderGame(ctx context.Context, tx pgx.Tx, j Job) error {
	var e gameEvent
	if json.Unmarshal(j.Payload, &e) != nil {
		return pgx.ErrNoRows
	}
	var g gameNotice
	cancel := j.Kind == "GAME_CANCELLED"
	// A manual command keeps its original timing version in the dedupe key,
	// but uses the game's current conditions and lineup at the send boundary.
	manual := j.Kind == "REMINDER" && strings.HasPrefix(e.RuleID, "manual:")
	now := n.now()
	err := tx.QueryRow(ctx, `SELECT g.title,g.booking_status,t.public_key,g.time_zone,g.starts_at,g.booking_deadline_at,
		`+availability.SeatsSQL+`,g.show_price,g.show_address,g.details,
		coalesce(g.cancellation_reason,''),coalesce(m.display_name,'')
		FROM game g JOIN team t ON t.id=g.team_id
		LEFT JOIN team_member m ON m.team_id=g.team_id AND m.id::text=$3
		WHERE g.team_id=$1 AND g.id=$2 AND (
			($4 AND g.status='CANCELLED' AND g.version=$5 AND g.roster_snapshot IS NOT NULL
				AND coalesce(g.ends_at,g.starts_at+interval '3 hours')>$6)
			OR (NOT $4 AND g.status='PUBLISHED' AND g.starts_at>$6 AND g.archived_at IS NULL
				AND g.roster_frozen_at IS NULL AND (g.timing_version=$7 OR $8)))`,
		j.TeamID, j.GameID, e.CancelledBy, cancel, e.Version, now, e.TimingVersion, manual).
		Scan(&g.title, &g.booking, &g.key, &g.zone, &g.start, &g.deadline, &g.availableSeats, &g.showPrice, &g.showAddress, &g.details, &g.reason, &g.cancelledBy)
	if err != nil {
		return err
	}
	zone, err := time.LoadLocation(g.zone)
	if err != nil {
		return err
	}
	when := g.start.In(zone).Format("02.01.2006 15:04")
	msg := gameMessage{title: cleanLabel(g.title), when: when, link: n.appURL + "?startapp=" + g.key}
	switch j.Kind {
	case "REMINDER":
		if e.ScheduledAt.IsZero() {
			e.ScheduledAt = j.RunAt // slots planned before scheduledAt was recorded
		}
		if g.booking == "DECLINED" || e.ScheduledAt.After(now) ||
			j.DedupeKey != fmt.Sprintf("REMINDER:%s:%d:%s", *j.GameID, e.TimingVersion, e.RuleID) {
			return pgx.ErrNoRows
		}
		if !manual {
			// After downtime or a delayed retry only the latest due reminder is useful.
			var newer bool
			err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM delivery_job WHERE team_id=$1 AND game_id=$2
				AND kind='REMINDER' AND payload->>'timingVersion'=$3 AND payload->>'ruleId' NOT LIKE 'manual:%'
				AND status<>'SUPERSEDED' AND coalesce((payload->>'scheduledAt')::timestamptz,run_at)>$4
				AND coalesce((payload->>'scheduledAt')::timestamptz,run_at)<=$5)`,
				j.TeamID, j.GameID, fmt.Sprint(e.TimingVersion), e.ScheduledAt, now).Scan(&newer)
			if err != nil {
				return err
			}
			if newer {
				return pgx.ErrNoRows
			}
		}
		switch {
		case g.booking == "CONFIRMED":
			msg.add("Бронь подтверждена.", "")
		case g.booking == "NOT_REQUESTED" && g.deadline != nil && !now.Before(*g.deadline):
			msg.add("Бронь под вопросом. Срок подачи заявки прошёл.", "")
		default:
			msg.add("Игра запланирована. Ждём подтверждение брони.", "")
		}
		fields := []string{"venue", "address", "price"}
		if string(g.details["format"]) == `"ONLINE"` {
			msg.add("Онлайн", "")
			fields = []string{"instructions", "price"}
		}
		for _, field := range fields {
			if g.visibleField(field) && len(g.details[field]) > 0 && string(g.details[field]) != "null" {
				msg.add("", fieldValue(field, g.details[field], zone))
			}
		}
	case "GAME_CHANGED":
		for _, f := range []struct{ key, label string }{
			{"startsAt", "Начало"}, {"endsAt", "Окончание"}, {"format", "Формат"}, {"venue", "Площадка"},
			{"address", "Адрес"}, {"instructions", "Как участвовать"}, {"price", "Цена"},
		} {
			if _, ok := e.Current[f.key]; !ok || !g.visibleField(f.key) {
				continue
			}
			old, next := fieldValue(f.key, e.Previous[f.key], zone), fieldValue(f.key, e.Current[f.key], zone)
			if old != next {
				msg.lines = append(msg.lines, noticeLine{prefix: f.label + ": ", previous: old, value: next, changed: true})
			}
		}
		if len(msg.lines) == 0 {
			return pgx.ErrNoRows
		}
		msg.prefix = "Изменения в игре "
	case "GAME_CANCELLED":
		if g.cancelledBy == "" || j.DedupeKey != fmt.Sprintf("GAME_CANCELLED:%s:%d", *j.GameID, e.Version) {
			return pgx.ErrNoRows
		}
		msg.prefix = "Игра отменена · "
		msg.add("Отменил(а) ", cleanLabel(g.cancelledBy))
		if g.reason != "" {
			msg.add("Причина: ", cleanLabel(g.reason))
		}
	}
	main, reserve, err := recipients(ctx, tx, j, cancel)
	if err != nil {
		return err
	}
	if len(main)+len(reserve) == 0 {
		return pgx.ErrNoRows
	}
	if j.Kind == "REMINDER" {
		msg.footer = fmt.Sprintf("Свободных мест: %d", g.availableSeats)
	}
	n.chatID = j.ChatID
	n.text, err = msg.render(main, reserve)
	return err
}

// Cancellation uses frozen names and queue order even if someone has since
// left the team. A guest has no member ID, including an invited guest.
func recipients(ctx context.Context, tx pgx.Tx, j Job, cancel bool) (main, reserve []noticeRecipient, err error) {
	rows, err := tx.Query(ctx, `WITH people AS (
		SELECT status,member_id,guest_name AS name,queue_seq FROM registration
		WHERE team_id=$1 AND game_id=$2 AND NOT $3 AND (status='MAIN' OR ($4 AND status='WAITLIST'))
		UNION ALL
		SELECT list.status,(p.item->>'memberId')::uuid,p.item->>'displayName',p.seq
		FROM game g CROSS JOIN (VALUES('MAIN','main'),('WAITLIST','waitlist')) list(status,field)
		CROSS JOIN LATERAL jsonb_array_elements(g.roster_snapshot->'lineup'->list.field) WITH ORDINALITY p(item,seq)
		WHERE g.team_id=$1 AND g.id=$2 AND $3)
		SELECT p.status,coalesce(u.telegram_user_id,0),coalesce(p.name,m.display_name),p.member_id IS NULL
		FROM people p LEFT JOIN team_member m ON m.team_id=$1 AND m.id=p.member_id
		LEFT JOIN app_user u ON u.id=m.user_id
		WHERE $3 OR p.member_id IS NULL OR m.active ORDER BY p.queue_seq`, j.TeamID, j.GameID, cancel, j.Kind != "REMINDER")
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var status, name string
		var user int64
		var guest bool
		if err := rows.Scan(&status, &user, &name, &guest); err != nil {
			return nil, nil, err
		}
		person := noticeRecipient{name: cleanLabel(name), user: user, guest: guest}
		if status == "MAIN" {
			main = append(main, person)
		} else {
			reserve = append(reserve, person)
		}
	}
	return main, reserve, rows.Err()
}

func (g gameNotice) visibleField(field string) bool {
	return (field != "price" || g.showPrice) && (field != "address" || g.showAddress)
}

func fieldValue(field string, value json.RawMessage, zone *time.Location) string {
	if string(value) == "null" || len(value) == 0 {
		return "не указано"
	}
	switch field {
	case "startsAt", "endsAt":
		var instant time.Time
		if json.Unmarshal(value, &instant) == nil {
			return instant.In(zone).Format("02.01.2006 15:04")
		}
	case "price":
		var price struct {
			Unit          string
			AmountKopecks *int64
			Extra         *struct {
				Description, Unit string
				AmountKopecks     *int64
			}
		}
		if json.Unmarshal(value, &price) == nil {
			label := PriceLabel(price.Unit, price.AmountKopecks)
			if extra := price.Extra; extra != nil {
				label += " + " + cleanLabel(extra.Description) + " " + PriceLabel(extra.Unit, extra.AmountKopecks)
			}
			return label
		}
	default:
		var s string
		if json.Unmarshal(value, &s) == nil {
			if field == "format" && s == "ONLINE" {
				return "онлайн"
			}
			if field == "format" && s == "OFFLINE" {
				return "очно"
			}
			return cleanLabel(s)
		}
	}
	return "не указано"
}

func PriceLabel(unit string, amount *int64) string {
	if unit == "FREE" {
		return "Бесплатно"
	}
	if amount == nil {
		return "Уточняется"
	}
	value := fmt.Sprint(*amount / 100)
	if *amount%100 != 0 {
		value += fmt.Sprintf(",%02d", *amount%100)
	}
	switch unit {
	case "PER_TEAM":
		return value + " ₽ за команду"
	case "PER_PERSON":
		return value + " ₽ с человека"
	default:
		return value + " ₽"
	}
}
