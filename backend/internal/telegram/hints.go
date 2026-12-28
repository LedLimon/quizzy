package telegram

import (
	"context"
	"errors"
	"log/slog"
	"net/url"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/LedLimon/quizzy/backend/internal/teams"
)

var setupHints = map[string]string{
	"ROLE_REQUIRED": "Попросите администратора группы выполнить /setup.",
	"BOT_RIGHTS":    "Назначьте бота администратором, разрешите отправлять и закреплять сообщения и повторите /setup.",
	"ADMIN_EXISTS":  "Чат уже подключён. Для передачи прав обратитесь к администратору команды.",
}

func queueSetupHint(id, chatID int64, reason string) operation {
	return func(ctx context.Context, tx pgx.Tx) error {
		if err := teams.LockChat(ctx, tx, chatID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO telegram_setup_hint(update_id, chat_id, reason)
			VALUES ($1,$2,$3) ON CONFLICT (update_id) DO NOTHING`, id, chatID, reason)
		return err
	}
}

// Claim and commit UNKNOWN before sending. If the process dies anywhere from
// this commit through recording the message ID, sending again is unsafe. Only
// a confirmed rate limit can make the same update eligible for another send.
func (s Updates) sendSetupHint(ctx context.Context) (bool, error) {
	var id, chatID int64
	var reason string
	var send bool
	err := s.Pool.QueryRow(ctx, `
		WITH candidate AS (
			SELECT update_id FROM telegram_setup_hint
			WHERE status='PENDING' AND run_at<=now() ORDER BY run_at,update_id
			LIMIT 1 FOR UPDATE SKIP LOCKED
		)
		UPDATE telegram_setup_hint h SET status=CASE
			WHEN EXISTS (SELECT FROM telegram_chat_migration WHERE old_chat_id=h.chat_id)
				OR EXISTS (SELECT FROM team WHERE chat_id=h.chat_id
					AND (status<>'ACTIVE' OR NOT bot_can_deliver))
			THEN 'FAILED' ELSE 'UNKNOWN' END, updated_at=now()
		FROM candidate c WHERE h.update_id=c.update_id
		RETURNING h.update_id,h.chat_id,h.reason,h.status='UNKNOWN'`).Scan(&id, &chatID, &reason, &send)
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
		"chat_id": {decimal(chatID)}, "text": {setupHints[reason]},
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
		slog.Warn("Telegram setup hint delivery unconfirmed", "update_id", id)
		return true, nil
	}
	_, err = s.Pool.Exec(ctx, `
		UPDATE telegram_setup_hint SET status=$2, message_id=nullif($3::bigint,0),
			run_at=now()+make_interval(secs=>$4), updated_at=now()
		WHERE update_id=$1 AND status='UNKNOWN'`, id, status, result.MessageID, delay)
	return true, err
}
