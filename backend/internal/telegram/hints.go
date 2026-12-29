package telegram

import (
	"context"
	"errors"
	"log/slog"
	"net/url"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/LedLimon/quizzy/backend/internal/teams"
)

var setupHints = map[string]string{
	"ROLE_REQUIRED": "Попросите администратора группы выполнить /setup.",
	"BOT_RIGHTS":    "Назначьте бота администратором, разрешите отправлять сообщения и повторите /setup.",
	"CONNECTED":     "Чат подключён к Quizzy.",
	"ADMIN_EXISTS":  "Чат уже подключён. Для передачи прав обратитесь к администратору команды.",
}

func queueSetupHint(id, chatID int64, reason, status string) operation {
	return func(ctx context.Context, tx pgx.Tx) error {
		if status == "FAILED" {
			if err := cancelUnboundHints(ctx, tx, chatID); err != nil {
				return err
			}
		}
		if err := teams.LockChat(ctx, tx, chatID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO telegram_setup_hint(update_id, chat_id, reason, status)
			VALUES ($1,$2,$3,$4) ON CONFLICT (update_id) DO NOTHING`, id, chatID, reason, status)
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
func (s Updates) sendSetupHint(ctx context.Context) (bool, error) {
	var id, chatID int64
	var reason, text string
	var send bool
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `
			SELECT update_id,chat_id,reason FROM telegram_setup_hint h
			WHERE status='PENDING' AND run_at<=now()
			  AND NOT EXISTS (SELECT FROM telegram_pending_migration WHERE chat_id IN (old_chat_id,new_chat_id))
			  AND NOT EXISTS (SELECT FROM telegram_paused_chat p WHERE p.chat_id=h.chat_id)
			ORDER BY run_at,update_id LIMIT 1 FOR UPDATE SKIP LOCKED`).Scan(&id, &chatID, &reason)
		if err != nil {
			return err
		}
		// Serialize the claim with a migration, disconnect or rights change.
		// Telegram I/O starts only after this transaction commits.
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
			var key string
			err = tx.QueryRow(ctx, `SELECT status='ACTIVE' AND bot_can_send, public_key
				FROM team WHERE chat_id=$1 FOR SHARE`, chatID).Scan(&send, &key)
			if errors.Is(err, pgx.ErrNoRows) {
				send = true // a first /setup may fail before creating a team
			} else if err != nil {
				return err
			}
			text = setupHints[reason]
			if reason == "CONNECTED" || reason == "ADMIN_EXISTS" {
				// Resolve the current binding under the chat lock, including
				// after a rate limit. Never reuse a link from an earlier send.
				send = send && key != "" && s.MiniAppURL != ""
				text += "\n" + s.MiniAppURL + "?startapp=" + url.QueryEscape(key)
			}
		}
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
	var result struct {
		MessageID int64 `json:"message_id"`
	}
	err = s.Client.call(ctx, "sendMessage", url.Values{
		"chat_id": {decimal(chatID)}, "text": {text},
	}, &result, 4*time.Second)

	var rejected *rejection
	var status string
	var delay int
	switch {
	case err == nil && result.MessageID > 0:
		status = "SENT"
	case errors.As(err, &rejected):
		status = "FAILED"
		if rejected.code == 429 && rejected.retryAfter > 0 {
			status, delay = "PENDING", rejected.retryAfter
		}
	default:
		slog.Warn("alert", "operation", "setup", "code", "HINT_UNKNOWN", "requestId", uuid.NewString())
		return true, nil
	}
	_, err = s.Pool.Exec(ctx, `
		UPDATE telegram_setup_hint SET status=CASE WHEN $2='PENDING' AND retry_blocked THEN 'FAILED' ELSE $2 END,
			message_id=nullif($3::bigint,0),
			run_at=now()+make_interval(secs=>$4), updated_at=now()
		WHERE update_id=$1 AND status='UNKNOWN'`, id, status, result.MessageID, delay)
	return true, err
}
