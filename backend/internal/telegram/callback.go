package telegram

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/LedLimon/quizzy/backend/internal/diagnostics"
	"github.com/LedLimon/quizzy/backend/internal/roster"
	"github.com/LedLimon/quizzy/backend/internal/teams"
)

const stalePin = "Открой актуальный закреп и попробуй ещё раз"

// Keep the answer in place of the command until Telegram acknowledges it.
// Recovery after a crash or network failure can now only resend the answer.
func (s Updates) processCallback(ctx context.Context, id int64, attempt int, e event, received time.Time) error {
	if e.Answer == "" {
		plan, err := s.prepareCallback(ctx, e)
		if err != nil {
			return err
		}
		err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
			tag, err := tx.Exec(ctx, `SELECT FROM telegram_inbox WHERE update_id=$1 AND attempts=$2
				AND status='PROCESSING' AND lease_until>clock_timestamp() FOR UPDATE`, id, attempt)
			if err != nil || tag.RowsAffected() == 0 {
				return err
			}
			// A failed write must roll back the registration and all effects
			// before we can record an error answer for this press.
			var answer string
			for {
				err = pgx.BeginFunc(ctx, tx, func(sub pgx.Tx) error {
					var applyErr error
					answer, applyErr = plan.apply(ctx, sub, e, received)
					return applyErr
				})
				var busy *pgconn.PgError
				if !errors.As(err, &busy) || busy.Code != "55P03" {
					break
				}
				// Release the game and membership before retrying a busy team.
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(25 * time.Millisecond):
				}
			}
			if err != nil {
				var dbErr *pgconn.PgError
				if ctx.Err() != nil || (attempt < 3 && errors.As(err, &dbErr) && (dbErr.Code == "40P01" || dbErr.Code == "40001")) {
					return err
				}
				diagnostics.Failure("", "callback", err)
				answer = "Не удалось изменить запись. Попробуй ещё раз"
			}
			e = event{CallbackID: e.CallbackID, Answer: answer}
			_, err = tx.Exec(ctx, "UPDATE telegram_inbox SET payload=$2,callback_answer=$3 WHERE update_id=$1", id, e, answer)
			return err
		})
		if err != nil || e.Answer == "" {
			return err
		}
	}
	err := s.Client.answerCallback(ctx, e.CallbackID, e.Answer)
	var rejected *rejection
	if errors.As(err, &rejected) && rejected.code == 400 {
		return nil // Telegram no longer accepts this query ID.
	}
	return err
}

func (c Client) answerCallback(ctx context.Context, id, text string) error {
	var ok bool
	err := c.call(ctx, "answerCallbackQuery", url.Values{
		"callback_query_id": {id}, "text": {text},
	}, &ok, 4*time.Second)
	if err == nil && !ok {
		return unavailable
	}
	return err
}

type callbackPlan struct {
	rejection string
	gameID    string
	member    teams.CallbackMember
	present   bool
	name      string
}

func (s Updates) prepareCallback(ctx context.Context, e event) (callbackPlan, error) {
	if e.Date <= 0 || e.ChatID >= 0 || e.UserID <= 0 || e.MessageID <= 0 || len(e.Data) != 34 ||
		(e.Data[:2] != "j:" && e.Data[:2] != "l:") {
		return callbackPlan{rejection: stalePin}, nil
	}
	game, err := uuid.Parse(e.Data[2:])
	if err != nil {
		return callbackPlan{rejection: stalePin}, nil
	}
	check, err := teams.PrepareCallback(ctx, s.Pool, e.ChatID, e.UserID)
	if err != nil {
		return callbackPlan{}, err
	}
	member, err := s.Client.lookup(ctx, e.ChatID, e.UserID)
	if err != nil || member.User.IsBot {
		return callbackPlan{rejection: "Не удалось проверить участие в чате. Попробуй ещё раз"}, nil
	}
	present, _ := member.present() // lookup already validated the status.
	return callbackPlan{gameID: game.String(), member: check, present: present,
		name: strings.TrimSpace(member.User.FirstName + " " + member.User.LastName)}, nil
}

func (p callbackPlan) apply(ctx context.Context, tx pgx.Tx, e event, received time.Time) (string, error) {
	if p.rejection != "" {
		return p.rejection, nil
	}
	if err := teams.LockChat(ctx, tx, e.ChatID); err != nil {
		if errors.Is(err, teams.ErrChatConflict) || errors.Is(err, teams.ErrNotFound) || errors.Is(err, teams.ErrUnavailable) {
			return stalePin, nil
		}
		return "", err
	}
	var team, status, booking, date string
	err := tx.QueryRow(ctx, `
		SELECT t.id,g.status,g.booking_status,to_char(g.starts_at AT TIME ZONE g.time_zone,'DD.MM')
		FROM game g JOIN team t ON t.id=g.team_id
		WHERE g.id=$1 AND t.chat_id=$2 AND t.status='ACTIVE' AND t.bot_can_deliver
			AND g.status<>'DRAFT'
			AND (g.starts_at AT TIME ZONE t.time_zone)::date < (clock_timestamp() AT TIME ZONE t.time_zone)::date + 14
		FOR UPDATE OF g`, p.gameID, e.ChatID).Scan(&team, &status, &booking, &date)
	if errors.Is(err, pgx.ErrNoRows) {
		return stalePin, nil
	}
	if err != nil {
		return "", err
	}
	// A roster writer on another game may hold this membership until
	// it increments the team revision. Wait for it without blocking that
	// increment, then recheck the team. Never wait on a manager that
	// already owns the team and needs this membership.
	if _, err := tx.Exec(ctx, `SELECT m.id FROM team_member m JOIN app_user u ON u.id=m.user_id
		WHERE m.team_id=$1 AND u.telegram_user_id=$2 FOR NO KEY UPDATE OF m`, team, e.UserID); err != nil {
		return "", err
	}
	err = tx.QueryRow(ctx, `SELECT id FROM team WHERE id=$1 AND chat_id=$2 AND status='ACTIVE'
		AND bot_can_deliver FOR NO KEY UPDATE NOWAIT`, team, e.ChatID).Scan(&team)
	if errors.Is(err, pgx.ErrNoRows) {
		return stalePin, nil
	}
	if err != nil {
		return "", err
	}
	valid, err := currentPin(ctx, tx, team, e.ChatID, e.MessageID)
	if err != nil || !valid {
		return stalePin, err
	}
	m, actor, err := p.member.Apply(ctx, tx, team, p.present, p.name)
	if errors.Is(err, teams.ErrNotFound) {
		return "Нет активного участия в команде. Открой «Мои игры» из закрепа", nil
	}
	if err != nil {
		return "", err
	}
	result, err := (roster.Service{}).ApplyCallback(ctx, tx, m, actor, p.gameID, e.Data[0] == 'l', received)
	switch err {
	case roster.ErrNotRegistered:
		return "Тебя нет в списке этой игры", nil
	case roster.ErrStale:
		return "Запись изменилась. Проверь «Мои игры»", nil
	case roster.ErrLeaveRequiresCaptain:
		return roster.LeaveRequiresCaptainMessage, nil
	case roster.ErrFull:
		return "Мест нет", nil
	case roster.ErrClosed:
		switch {
		case status == "CANCELLED":
			return "Игра отменена", nil
		case status == "FINISHED":
			return "Игра завершена", nil
		case booking == "DECLINED":
			return "В брони отказано, запись приостановлена", nil
		default:
			return "Запись закрыта", nil
		}
	case nil:
		if result.JoinedMain {
			return fmt.Sprintf("Ты в составе на %s, место %d из %d", date, result.Roster.MainCount, result.Roster.Capacity), nil
		}
		return result.Message, nil
	default:
		return "", err
	}
}

// A pending edit keeps the displayed buttons valid. A recovery decision,
// confirmed deletion or newly observed replacement invalidates the old pin
// until a successful delivery confirms the current message.
func currentPin(ctx context.Context, tx pgx.Tx, team string, chat, message int64) (bool, error) {
	var valid bool
	err := tx.QueryRow(ctx, `
		WITH pins AS (
			SELECT id,status,attempts,message_id,updated_at FROM delivery_job WHERE team_id=$1 AND kind='REFRESH_PIN'
		), latest AS (
			SELECT j.message_id,a.chat_id,j.updated_at FROM pins j
			LEFT JOIN delivery_attempt a ON a.job_id=j.id AND a.attempt=j.attempts
			WHERE j.status='SENT' ORDER BY j.updated_at DESC LIMIT 1
		)
		SELECT EXISTS (SELECT FROM latest l WHERE l.chat_id=$2 AND l.message_id=$3
			AND NOT EXISTS (SELECT FROM pins WHERE status IN ('UNKNOWN','SENDING'))
			AND NOT EXISTS (SELECT FROM pins j JOIN delivery_attempt a ON a.job_id=j.id
				WHERE a.checked_at >= l.updated_at OR a.pin_observed_at >= l.updated_at))`, team, chat, message).Scan(&valid)
	return valid, err
}
