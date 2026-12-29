package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// The original unnumbered key is always promotion 1, including on replay.
func PromotionKey(id string, number int64) string {
	if number == 1 {
		return "promoted:" + id
	}
	return fmt.Sprintf("promoted:%s:%d", id, number)
}

type NotificationSender struct {
	Now        func() time.Time
	MiniAppURL string
	Send       func(ctx context.Context, chatID int64, html string) (int64, error)
}

func (s NotificationSender) Worker(pool *pgxpool.Pool) Worker {
	return Worker{
		Pool: pool, Prepare: s.prepare, now: s.Now,
		kinds: []string{"PROMOTED", "SEAT_REMOVED", "BOOK_NOW", "LOW_ROSTER", "SEAT_CONFLICT", "BOOKING_DECLINED",
			"CHECK_BOOKING", "BOOKING_DEADLINE", "REMINDER", "GAME_CHANGED", "GAME_CANCELLED"},
	}
}

type notification struct {
	now       func() time.Time
	rule      string
	appURL    string
	eventID   string
	number    int64
	chatID    int64
	text      string
	dmVersion int64
}

func (s NotificationSender) prepare(_ context.Context, j Job) (Request, error) {
	var e struct {
		RegistrationID, TaskID string
		RuleID                 string
		PromotionNumber        *int64
	}
	if j.GameID == nil || j.ChatID >= 0 || json.Unmarshal(j.Payload, &e) != nil {
		return Request{}, ErrPermanent
	}
	n := &notification{appURL: s.MiniAppURL, eventID: e.TaskID, now: s.Now, rule: e.RuleID}
	if n.now == nil {
		n.now = time.Now
	}
	if j.Kind == "REMINDER" || j.Kind == "GAME_CHANGED" || j.Kind == "GAME_CANCELLED" {
		n.eventID = *j.GameID
	}
	if j.Kind == "SEAT_REMOVED" {
		n.eventID = e.RegistrationID
		if j.DedupeKey != "seat-removed:"+n.eventID {
			return Request{}, ErrPermanent
		}
	} else if j.Kind == "PROMOTED" {
		n.eventID, n.number = e.RegistrationID, 1
		if e.PromotionNumber != nil {
			n.number = *e.PromotionNumber
		}
		if n.number < 1 || j.DedupeKey != PromotionKey(n.eventID, n.number) {
			return Request{}, ErrPermanent
		}
	}
	if uuid.Validate(n.eventID) != nil {
		return Request{}, ErrPermanent
	}
	return Request{notice: n, Send: func(ctx context.Context) (int64, error) {
		return s.Send(ctx, n.chatID, n.text)
	}}, nil
}

// Resolve inside the transaction that commits SENDING. No Telegram call is
// made under a lock. A rejected DM gets its own attempt and fresh resolution.
func (n *notification) bind(ctx context.Context, tx pgx.Tx, l lease) (string, error) {
	err := n.render(ctx, tx, l.Job)
	if errors.Is(err, pgx.ErrNoRows) {
		_, err = tx.Exec(ctx, `UPDATE delivery_job SET status='SUPERSEDED',lease_until=NULL WHERE id=$1`, l.id)
		return "SUPERSEDED", err
	}
	if err != nil {
		return "", err
	}
	if n.chatID == l.ChatID {
		// The captain or their Start status can change between claim and bind.
		tag, err := tx.Exec(ctx, `
			UPDATE delivery_job j SET status='PENDING', lease_until=NULL
			FROM team t WHERE j.id=$1 AND t.id=j.team_id
			  AND (NOT t.bot_can_send OR `+chatPaused+`)`, l.id)
		if err != nil || tag.RowsAffected() != 0 {
			return "PENDING", err
		}
		return "SENDING", nil
	}
	// A private chat has its own retry_after, shared across the user's teams.
	tag, err := tx.Exec(ctx, `
		UPDATE delivery_job SET status='PENDING', lease_until=NULL, run_at=p.until
		FROM (SELECT max(retry_at) AS until FROM delivery_attempt WHERE chat_id=$2) p
		WHERE id=$1 AND p.until>clock_timestamp()`, l.id, n.chatID)
	if err != nil || tag.RowsAffected() != 0 {
		return "PENDING", err
	}
	_, err = tx.Exec(ctx, `UPDATE delivery_attempt SET chat_id=$3 WHERE job_id=$1 AND attempt=$2`, l.id, l.attempt, n.chatID)
	return "SENDING", err
}

// Lock the current recipient before checking the clock. A concurrent change
// to their membership or task can hold this statement up past kickoff.
func (n *notification) render(ctx context.Context, tx pgx.Tx, j Job) error {
	if j.Kind == "REMINDER" || j.Kind == "GAME_CHANGED" || j.Kind == "GAME_CANCELLED" {
		return n.renderGame(ctx, tx, j)
	}
	var user int64
	var name, guest string
	var dm bool
	var err error
	if j.Kind == "PROMOTED" || j.Kind == "SEAT_REMOVED" {
		// An unlinked guest has no Telegram recipient. In particular, never
		// match guest_name to another member or substitute the person adding it.
		err = tx.QueryRow(ctx, `
			SELECT u.telegram_user_id, m.display_name, coalesce(r.guest_name,'')
			FROM registration r
			JOIN team_member m ON m.team_id=r.team_id AND m.id=coalesce(r.member_id,r.invited_by) AND m.active
			JOIN app_user u ON u.id=m.user_id
			WHERE r.team_id=$1 AND r.game_id=$2 AND r.id=$3 AND (
				($5='PROMOTED' AND r.status='MAIN' AND r.promoted_at IS NOT NULL AND r.promotion_number=$4)
				OR ($5='SEAT_REMOVED' AND r.status='LEFT' AND NOT EXISTS (
					SELECT FROM registration newer WHERE newer.game_id=r.game_id AND newer.team_id=r.team_id
					  AND newer.member_id=r.member_id AND newer.queue_seq>r.queue_seq
				)))
			FOR SHARE OF m`, j.TeamID, j.GameID, n.eventID, n.number, j.Kind).Scan(&user, &name, &guest)
	} else {
		err = tx.QueryRow(ctx, `
			SELECT u.telegram_user_id, m.display_name, u.can_dm, u.version
			FROM captain_task c
			JOIN game g ON g.team_id=c.team_id AND g.id=c.game_id
			JOIN team_member m ON m.team_id=c.team_id AND m.id=c.assignee_id AND (current_captain(g,m)
				OR (c.kind IN ('CHECK_BOOKING','BOOKING_DEADLINE') AND g.captain_id IS NULL AND m.active AND m.role='ADMIN'))
			JOIN app_user u ON u.id=m.user_id
			WHERE c.team_id=$1 AND c.game_id=$2 AND c.id=$3 AND c.kind=$4 AND c.reason_key=$5
			  AND c.status='OPEN' AND (c.kind<>'CHECK_BOOKING' OR c.due_at=g.starts_at)
			  AND (c.kind<>'LOW_ROSTER' OR NOT g.prebooked OR g.prebooking_checked)
			  FOR SHARE OF c,m,u`,
			j.TeamID, j.GameID, n.eventID, j.Kind, j.DedupeKey).Scan(&user, &name, &dm, &n.dmVersion)
	}
	if err != nil {
		return err
	}
	if user <= 0 {
		return pgx.ErrNoRows
	}

	var title, when, key, booking string
	var count, minimum, capacity int
	var cycle int64
	var deadline *time.Time
	now := n.now()
	err = tx.QueryRow(ctx, `
		SELECT g.title, to_char(g.starts_at AT TIME ZONE g.time_zone,'DD.MM.YYYY HH24:MI'), t.public_key,
			g.booking_status, g.min_to_book, g.threshold_cycle, g.booking_deadline_at,
			CASE WHEN g.booking_status='CONFIRMED' THEN least(g.capacity,g.confirmed_seats) ELSE g.capacity END,
			(SELECT count(*) FROM registration WHERE team_id=g.team_id AND game_id=g.id AND status='MAIN')
		FROM game g JOIN team t ON t.id=g.team_id
		WHERE g.team_id=$1 AND g.id=$2 AND g.status='PUBLISHED' AND g.roster_frozen_at IS NULL
		  AND g.archived_at IS NULL AND g.starts_at>$3`, j.TeamID, j.GameID, now).
		Scan(&title, &when, &key, &booking, &minimum, &cycle, &deadline, &capacity, &count)
	if err != nil {
		return err
	}

	var body string
	switch {
	case (j.Kind == "CHECK_BOOKING" || j.Kind == "BOOKING_DEADLINE") &&
		BookingWarningDue(n.rule, booking, count, min(minimum, capacity), deadline, now):
		body = BookingWarning(n.rule, count, min(minimum, capacity))
	case j.Kind == "SEAT_REMOVED":
		body = "капитан снял твою запись из-за нехватки мест."
		if guest != "" {
			body = fmt.Sprintf("капитан снял запись гостя «%s» из-за нехватки мест.", visible(guest))
		}
	case j.Kind == "PROMOTED" && booking != "DECLINED":
		body = "освободилось место! Ты в основном составе."
		if guest != "" {
			body = fmt.Sprintf("твой гость «%s» перешёл из резерва в основной состав.", visible(guest))
		}
	case j.Kind == "BOOK_NOW" && booking == "NOT_REQUESTED" && count >= minimum &&
		cycle > 0 && j.DedupeKey == fmt.Sprintf("book:%s:%d", *j.GameID, cycle):
		body = fmt.Sprintf("пора бронировать игру. В составе %d.", count)
	case j.Kind == "LOW_ROSTER" && (booking == "REQUESTED" || booking == "CONFIRMED") && count < min(minimum, capacity):
		body = fmt.Sprintf("в составе %d при минимуме %d. Проверь число мест.", count, min(minimum, capacity))
	case j.Kind == "SEAT_CONFLICT" && booking == "CONFIRMED" && count > capacity:
		body = fmt.Sprintf("в составе %d, подтверждено мест %d. Уточни бронь.", count, capacity)
	case j.Kind == "BOOKING_DECLINED" && booking == "DECLINED":
		body = "в брони отказано. Проверь задачу по игре."
	default:
		return pgx.ErrNoRows
	}

	n.chatID = j.ChatID
	addressee := fmt.Sprintf(`<a href="tg://user?id=%d">%s</a>`, user, visible(name))
	if dm {
		n.chatID = user
		addressee = visible(name)
	}
	n.text = fmt.Sprintf("%s, %s\n<b>%s</b> · %s\n<a href=\"%s\">Открыть расписание</a>",
		addressee, body, visible(title), when, html.EscapeString(n.appURL+"?startapp="+key))
	return nil
}

// BookingWarningDue is checked both when opening a task and when binding
// its recipient. Delayed warnings must not displace a more urgent one.
func BookingWarningDue(rule, booking string, count, minimum int, deadline *time.Time, now time.Time) bool {
	urgent := booking == "NOT_REQUESTED" && deadline != nil && !now.Before(deadline.Add(-2*time.Hour))
	switch rule {
	case "dayBefore":
		return !urgent && booking != "DECLINED" && (booking != "CONFIRMED" || count < minimum)
	case "beforeDeadline":
		return urgent && now.Before(*deadline)
	case "deadline":
		return urgent && !now.Before(*deadline)
	default:
		return false
	}
}

func BookingWarning(rule string, count, minimum int) string {
	message := "Проверь бронь и состав"
	switch rule {
	case "beforeDeadline":
		message = "До срока подачи заявки осталось не больше двух часов. Заявка не подана"
	case "deadline":
		message = "Срок подачи заявки наступил. Бронь под вопросом"
	}
	return fmt.Sprintf("%s. В составе %d при минимуме %d", message, count, minimum)
}

// Arbitrary names must not introduce another mention or a second line.
func visible(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > 256 {
		s = string(r[:255]) + "…"
	}
	return html.EscapeString(strings.ReplaceAll(s, "@", "@\u200b"))
}
