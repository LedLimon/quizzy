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

const staleButton = "Кнопка больше не действует. Открой «Мои игры»"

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
					answer, applyErr = s.applyCallback(ctx, sub, id, plan, e, received)
					return applyErr
				})
				var busy *pgconn.PgError
				if !errors.As(err, &busy) || busy.Code != "55P03" {
					break
				}
				// Release the game and membership before retrying a busy team or post.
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
				answer = s.refusal("Не удалось изменить запись. Попробуй ещё раз")
				if isSetupButton(e.Data) {
					answer = retrySetup
				}
			}
			e = event{CallbackID: e.CallbackID, Answer: answer}
			_, err = tx.Exec(ctx, "UPDATE telegram_inbox SET payload=$2,callback_answer=$3 WHERE update_id=$1", id, e, answer)
			return err
		})
		if err != nil || e.Answer == "" {
			return err
		}
	}
	err := s.answerCallback(ctx, e.CallbackID, e.Answer)
	var rejected *rejection
	if errors.As(err, &rejected) && rejected.code == 400 {
		return nil // Telegram no longer accepts this query ID.
	}
	return err
}

// The inbox keeps the complete plain-text fallback for replays. Never put
// a team key or any data from an untrusted button in the link.
func (s Updates) refusal(reason string) string {
	if s.MiniAppURL == "" {
		return reason
	}
	return reason + "\n" + s.MiniAppURL
}

func (s Updates) answerCallback(ctx context.Context, id, answer string) error {
	form := url.Values{"callback_query_id": {id}, "text": {answer}}
	send := func() error {
		var ok bool
		err := s.Client.call(ctx, "answerCallbackQuery", form, &ok, 4*time.Second)
		if err == nil && !ok {
			return unavailable
		}
		return err
	}
	if reason, linked := strings.CutSuffix(answer, "\n"+s.MiniAppURL); linked && s.MiniAppURL != "" {
		form.Set("text", reason)
		form.Set("url", s.MiniAppURL)
		err := send()
		var rejected *rejection
		if !errors.As(err, &rejected) || rejected.code != 400 {
			return err
		}
		// Telegram can reject a redirect on a non-game button.
		form.Del("url")
		form.Set("text", answer)
		form.Set("show_alert", "true")
	}
	return send()
}

type callbackPlan struct {
	rejection   string
	setup       *teams.SetupPlan
	setupChatID int64
	welcomeKey  string
	gameID      string
	offerID     string
	holdID      string
	member      teams.CallbackMember
	present     bool
	name        string
}

func (s Updates) prepareCallback(ctx context.Context, e event) (callbackPlan, error) {
	if isSetupButton(e.Data) {
		return s.prepareWelcome(ctx, e)
	}
	if e.Date <= 0 || e.ChatID >= 0 || e.UserID <= 0 || e.MessageID <= 0 || len(e.Data) != 34 ||
		(e.Data[:2] != "j:" && e.Data[:2] != "l:" && e.Data[:2] != "a:" && e.Data[:2] != "d:") {
		return callbackPlan{rejection: staleButton}, nil
	}
	target, err := uuid.Parse(e.Data[2:])
	if err != nil {
		return callbackPlan{rejection: staleButton}, nil
	}
	p := callbackPlan{gameID: target.String()}
	if e.Data[0] == 'a' || e.Data[0] == 'd' {
		// The button contains only an opaque offer ID. Resolve the game
		// here, then verify the exact delivery and hold under its lock.
		p.offerID = target.String()
		err = s.Pool.QueryRow(ctx, `
			SELECT r.game_id,coalesce(r.original_offer_id,r.seat_offer_id)
			FROM registration r JOIN team t ON t.id=r.team_id
			WHERE r.seat_offer_id=$1 AND t.chat_id=$2`, p.offerID, e.ChatID).Scan(&p.gameID, &p.holdID)
		if errors.Is(err, pgx.ErrNoRows) {
			return callbackPlan{rejection: staleButton}, nil
		}
		if err != nil {
			return callbackPlan{}, err
		}
	}
	check, err := teams.PrepareCallback(ctx, s.Pool, e.ChatID, e.UserID)
	if err != nil {
		return callbackPlan{}, err
	}
	member, err := s.Client.lookup(ctx, e.ChatID, e.UserID)
	if err != nil || member.User.IsBot {
		return callbackPlan{rejection: "Не удалось проверить участие в чате. Попробуй ещё раз"}, nil
	}
	p.present, _ = member.present() // lookup already validated the status.
	p.member = check
	p.name = strings.TrimSpace(member.User.FirstName + " " + member.User.LastName)
	return p, nil
}

func (s Updates) applyCallback(ctx context.Context, tx pgx.Tx, id int64, p callbackPlan, e event, received time.Time) (string, error) {
	if p.rejection != "" {
		if isSetupButton(e.Data) {
			return p.rejection, nil
		}
		return s.refusal(p.rejection), nil
	}
	if p.setup != nil {
		e.ChatID = p.setupChatID
	}
	if err := teams.LockChat(ctx, tx, e.ChatID); err != nil {
		if errors.Is(err, teams.ErrChatConflict) || errors.Is(err, teams.ErrNotFound) || errors.Is(err, teams.ErrUnavailable) {
			if p.setup != nil {
				return staleWelcome, nil
			}
			return s.refusal(staleButton), nil
		}
		return "", err
	}
	if p.setup != nil {
		return applyWelcome(ctx, tx, id, p, e)
	}
	var team, status, booking, date string
	var publication *string
	err := tx.QueryRow(ctx, `
		SELECT t.id,g.publication_id,g.status,g.booking_status,to_char(g.starts_at AT TIME ZONE g.time_zone,'DD.MM')
		FROM game g JOIN team t ON t.id=g.team_id
		WHERE g.id=$1 AND t.chat_id=$2 AND t.status='ACTIVE'
			AND CASE WHEN $3 THEN t.bot_can_send ELSE t.bot_can_deliver END
			AND g.status<>'DRAFT'
			AND ($3 OR g.publication_id IS NOT NULL OR
				(g.starts_at AT TIME ZONE t.time_zone)::date < (clock_timestamp() AT TIME ZONE t.time_zone)::date + 14)
		FOR UPDATE OF g`, p.gameID, e.ChatID, p.offerID != "").Scan(&team, &publication, &status, &booking, &date)
	if errors.Is(err, pgx.ErrNoRows) {
		return s.refusal(staleButton), nil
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
		AND CASE WHEN $3 THEN bot_can_send ELSE bot_can_deliver END
		FOR NO KEY UPDATE NOWAIT`, team, e.ChatID, p.offerID != "").Scan(&team)
	if errors.Is(err, pgx.ErrNoRows) {
		return s.refusal(staleButton), nil
	}
	if err != nil {
		return "", err
	}
	var valid bool
	if p.offerID != "" {
		valid, err = currentOfferMessage(ctx, tx, team, p, e)
	} else {
		valid, err = currentMessage(ctx, tx, team, publication, e.ChatID, e.MessageID)
	}
	if err != nil || !valid {
		return s.refusal(staleButton), err
	}
	m, actor, err := p.member.Apply(ctx, tx, team, p.present, p.name)
	if errors.Is(err, teams.ErrNotFound) {
		return s.refusal("Нет активного участия в команде. Открой «Мои игры»"), nil
	}
	if err != nil {
		return "", err
	}
	var result roster.CallbackChange
	if p.offerID != "" {
		result.RosterResult, err = (roster.Service{}).ApplyOfferCallback(ctx, tx, m, actor, p.gameID, p.holdID, e.Data[0] == 'a')
	} else {
		result, err = (roster.Service{}).ApplyCallback(ctx, tx, m, actor, p.gameID, e.Data[0] == 'l', received)
	}
	switch err {
	case roster.ErrStaleOffer, teams.ErrRoleRequired:
		return s.refusal(staleButton), nil
	case roster.ErrNotRegistered:
		return s.refusal("Тебя нет в списке этой игры"), nil
	case roster.ErrStale:
		return s.refusal("Запись изменилась. Проверь «Мои игры»"), nil
	case roster.ErrLeaveRequiresCaptain:
		return roster.LeaveRequiresCaptainMessage, nil
	case roster.ErrFull:
		return s.refusal("Мест нет"), nil
	case roster.ErrClosed:
		switch {
		case status == "CANCELLED":
			return s.refusal("Игра отменена"), nil
		case status == "FINISHED":
			return s.refusal("Игра завершена"), nil
		case booking == "DECLINED":
			return s.refusal("В брони отказано, запись приостановлена"), nil
		default:
			return s.refusal("Запись закрыта"), nil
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

// Check both the original addressee and current authority before Apply
// can create or change a membership for somebody pressing another's button.
func currentOfferMessage(ctx context.Context, tx pgx.Tx, team string, p callbackPlan, e event) (bool, error) {
	var valid bool
	err := tx.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT FROM seat_offer_message sent
			JOIN registration r ON r.team_id=sent.team_id AND r.game_id=sent.game_id AND r.id::text=sent.registration_id
			JOIN registration_responsible m ON m.registration_id=r.id AND m.member_id::text=sent.member_id
			WHERE sent.team_id=$1 AND sent.game_id=$2 AND sent.chat_id=$3 AND sent.message_id=$4
				AND r.seat_offer_id=$5 AND sent.dedupe_key='seat-offer:'||r.seat_offer_id AND m.telegram_user_id=$6
		)`, team, p.gameID, e.ChatID, e.MessageID, p.offerID, e.UserID).Scan(&valid)
	return valid, err
}

// The game lock fixes the publication ID. Keep its address locked through
// the roster write, yielding to delivery if it is replacing the message.
// Pending edits keep the previous rendered revision valid. Deletion and
// recovery clear it until the replacement has been delivered.
func currentMessage(ctx context.Context, tx pgx.Tx, team string, publication *string, chat, message int64) (bool, error) {
	if publication != nil {
		var rendered bool
		err := tx.QueryRow(ctx, `
			SELECT p.rendered_revision IS NOT NULL
			FROM publication p
			WHERE p.team_id=$1 AND p.id=$2 AND p.chat_id=$3 AND p.message_id=$4
				AND (p.rendered_revision IS NOT NULL OR (p.format IS NULL AND p.last_success_at IS NOT NULL))
				AND NOT EXISTS (SELECT FROM delivery_job j WHERE j.team_id=p.team_id
					AND j.publication_id=p.id AND j.kind='REFRESH_PIN' AND j.status IN ('UNKNOWN','SENDING'))
			FOR NO KEY UPDATE OF p NOWAIT`, team, publication, chat, message).Scan(&rendered)
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		if err != nil || rendered {
			return rendered, err
		}
	}

	// Legacy sends can lack a revision or a publication ID. Only a
	// confirmed delivery in the same scope can authorize such a button.
	var valid bool
	err := tx.QueryRow(ctx, `
		WITH latest AS (
			SELECT chat_id,message_id,confirmed FROM publication_message_history
			WHERE team_id=$1 AND publication_id IS NOT DISTINCT FROM $2::uuid
			ORDER BY observed_at DESC, confirmed, id LIMIT 1
		)
		SELECT EXISTS (SELECT FROM latest WHERE confirmed AND chat_id=$3 AND message_id=$4)
			AND NOT EXISTS (SELECT FROM delivery_job WHERE team_id=$1 AND kind='REFRESH_PIN'
				AND publication_id IS NOT DISTINCT FROM $2::uuid AND status IN ('UNKNOWN','SENDING'))
			AND NOT EXISTS (SELECT FROM publication WHERE chat_id=$3 AND message_id=$4 AND id IS DISTINCT FROM $2)`,
		team, publication, chat, message).Scan(&valid)
	return valid, err
}
