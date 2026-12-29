package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/LedLimon/quizzy/backend/internal/teams"
)

var setupHints = map[string]string{
	"WELCOME":       welcomeText,
	"START":         startText,
	"ROLE_REQUIRED": "Для подключения нужны права администратора группы.",
	"BOT_RIGHTS":    "Назначьте бота администратором, разрешите отправлять сообщения и повторите /setup.",
	"CONNECTED":     "Чат подключён к Quizzy.",
}

func queueSetupHint(id, chatID, recipientID int64, reason, status string) operation {
	return func(ctx context.Context, tx pgx.Tx) error {
		if err := teams.LockChat(ctx, tx, chatID); err != nil {
			return err
		}
		if status == "FAILED" {
			if err := cancelUnboundHints(ctx, tx, chatID); err != nil {
				return err
			}
		}
		// The first successful connection (including manual /setup) consumes
		// the invitation in the grant transaction. Only that reply may edit it.
		_, err := tx.Exec(ctx, `WITH welcome AS (
			UPDATE telegram_setup_hint SET welcome_key=NULL, retry_blocked=true,
				status=CASE WHEN status='PENDING' THEN 'FAILED' ELSE status END
			WHERE chat_id=$2 AND welcome_key IS NOT NULL AND status<>'FAILED' AND $3='CONNECTED' AND recipient_id=$5
			RETURNING message_id
		)
		INSERT INTO telegram_setup_hint(update_id, chat_id, reason, status, edit_message_id, recipient_id)
		VALUES ($1,$2,$3,$4,(SELECT message_id FROM welcome),$5) ON CONFLICT (update_id) DO NOTHING`, id, chatID, reason, status, recipientID)
		return err
	}
}

// A rejected first setup has no team row to record a later revocation.
// Cancel a pending retry there too. An in-flight send stays UNKNOWN until
// its outcome is known, but a delayed 429 must not re-enable it.
func cancelUnboundHints(ctx context.Context, tx pgx.Tx, chatID int64) error {
	_, err := tx.Exec(ctx, `UPDATE telegram_setup_hint SET retry_blocked=true,
			status=CASE WHEN status='PENDING' THEN 'FAILED' ELSE status END, updated_at=now()
		WHERE chat_id=$1 AND status IN ('PENDING','UNKNOWN') AND NOT retry_blocked
		  AND NOT EXISTS (SELECT FROM team WHERE chat_id=$1)`, chatID)
	return err
}

// Claim and commit UNKNOWN before sending. If the process dies anywhere from
// this commit through recording the message ID, sending again is unsafe. Only
// a confirmed rate limit can make the same update eligible for another send.
// An edit, in contrast, can safely be repeated at the same address.
func (s Updates) sendSetupHint(ctx context.Context) (bool, error) {
	var id, chatID, editID, recipientID int64
	var reason, text, key, title string
	var button PinButton
	var send bool
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `
			SELECT update_id,chat_id,reason,coalesce(welcome_key::text,''),coalesce(edit_message_id,0),coalesce(recipient_id,0),coalesce(group_title,'')
			FROM telegram_setup_hint h
			WHERE ((status='PENDING' AND run_at<=now()) OR
				(status='UNKNOWN' AND edit_message_id IS NOT NULL AND updated_at < now()-interval '1 minute'))
			  AND NOT EXISTS (SELECT FROM telegram_pending_migration WHERE chat_id IN (old_chat_id,new_chat_id))
			  AND NOT EXISTS (SELECT FROM telegram_paused_chat p WHERE p.chat_id=h.chat_id)
			ORDER BY run_at,update_id LIMIT 1 FOR UPDATE SKIP LOCKED`).Scan(&id, &chatID, &reason, &key, &editID, &recipientID, &title)
		if err != nil {
			return err
		}
		// Setup and removal take the chat lock before changing the welcome.
		// Yield the row instead of waiting for that lock in reverse order.
		var locked bool
		if err := tx.QueryRow(ctx, "SELECT pg_try_advisory_xact_lock($1)", chatID).Scan(&locked); err != nil {
			return err
		}
		if !locked {
			return pgx.ErrNoRows
		}
		err = teams.LockChat(ctx, tx, chatID)
		switch {
		case errors.Is(err, teams.ErrNotFound), errors.Is(err, teams.ErrChatConflict):
			send = false
		case err != nil:
			return err
		default:
			var paused bool
			if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT FROM telegram_paused_chat WHERE chat_id=$1)", chatID).Scan(&paused); err != nil {
				return err
			}
			if paused {
				return pgx.ErrNoRows
			}
			var publicKey string
			err = tx.QueryRow(ctx, `SELECT status='ACTIVE' AND bot_can_send, public_key,name
				FROM team WHERE chat_id=$1 FOR SHARE`, chatID).Scan(&send, &publicKey, &title)
			if errors.Is(err, pgx.ErrNoRows) {
				send = true // a first /setup may fail before creating a team
			} else if err != nil {
				return err
			}
			text = setupHints[reason]
			if reason == "START" {
				send = recipientID == chatID && s.Client.Username != ""
				button = PinButton{Text: "➕ Добавить в группу", URL: "https://t.me/" + s.Client.Username + "?startgroup&admin=manage_chat"}
			}
			if reason == "WELCOME" {
				send = errors.Is(err, pgx.ErrNoRows) && key != ""
				if title == "" {
					title = "Без названия"
				}
				text = fmt.Sprintf(welcomeText, title)
				button = PinButton{Text: "Подключить команду", CallbackData: "s:" + strings.ReplaceAll(key, "-", "")}
			}
			if reason == "CONNECTED" {
				// Resolve the current binding under the chat lock, including
				// after a rate limit. Never reuse a link from an earlier send.
				send = send && publicKey != "" && s.MiniAppURL != ""
				text = "✅ Команда «" + title + "» подключена!\n\nТы администратор команды. Теперь можешь назначить капитанов и создать первую игру."
				button = PinButton{Text: "Открыть Quizzy", URL: s.MiniAppURL + "?startapp=" + url.QueryEscape(publicKey)}
			}
		}
		send = send && recipientID > 0 && text != ""
		_, err = tx.Exec(ctx, `UPDATE telegram_setup_hint SET
			status=CASE WHEN $2 THEN 'UNKNOWN' ELSE 'FAILED' END, updated_at=now()
			WHERE update_id=$1`, id, send)
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}

	if !send {
		return true, nil
	}
	return true, s.deliverSetupHint(ctx, id, recipientID, editID, text, button)
}

func (s Updates) deliverSetupHint(ctx context.Context, id, recipientID, editID int64, text string, button PinButton) error {
	var result struct {
		MessageID int64 `json:"message_id"`
	}
	form := url.Values{"chat_id": {decimal(recipientID)}, "text": {text}}
	if button.Text != "" {
		markup, err := json.Marshal(PinKeyboard{Rows: [][]PinButton{{button}}})
		if err != nil {
			return err
		}
		form.Set("reply_markup", string(markup))
	}
	var err error
	var rejected *rejection
	if editID != 0 {
		form.Set("message_id", decimal(editID))
		err = s.Client.call(ctx, "editMessageText", form, &result, 4*time.Second)
		if errors.As(err, &rejected) && rejected.code == 400 {
			if rejected.reason == unchangedMessage {
				err, result.MessageID = nil, editID
			} else {
				// Persist the transition before the non-idempotent fallback.
				// Losing its response must never repeat either operation.
				tag, err := s.Pool.Exec(ctx, `UPDATE telegram_setup_hint SET edit_message_id=NULL
					WHERE update_id=$1 AND status='UNKNOWN' AND edit_message_id=$2`, id, editID)
				if err != nil || tag.RowsAffected() == 0 {
					return err
				}
				editID = 0
				form.Del("message_id")
			}
		}
	}
	if editID == 0 {
		err = s.Client.call(ctx, "sendMessage", form, &result, 4*time.Second)
	}
	var status string
	var delay int
	switch {
	case err == nil && result.MessageID > 0 && (editID == 0 || result.MessageID == editID):
		status = "SENT"
	case errors.As(err, &rejected):
		status = "FAILED"
		if rejected.code == 429 && rejected.retryAfter > 0 {
			status, delay = "PENDING", rejected.retryAfter
		}
	default:
		slog.Warn("alert", "operation", "setup", "code", "HINT_UNKNOWN", "requestId", uuid.NewString())
		return nil
	}
	_, err = s.Pool.Exec(ctx, `
		UPDATE telegram_setup_hint SET status=CASE WHEN $2='PENDING' AND retry_blocked THEN 'FAILED' ELSE $2 END,
			message_id=nullif($3::bigint,0),
			run_at=now()+make_interval(secs=>$4), updated_at=now()
		WHERE update_id=$1 AND status='UNKNOWN'`, id, status, result.MessageID, delay)
	return err
}
