package telegram

import (
	"context"
	"errors"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/LedLimon/quizzy/backend/internal/teams"
)

const startText = "👋 Привет! Я Quizzy. Помогу организовывать квизы, собирать состав и вести резерв.\n\n" +
	"Добавь меня в чат команды как администратора. Я пришлю кнопку подключения сюда."
const welcomeText = "🎉 Меня добавили в группу «%s».\n\nПодключим её к Quizzy?"

func botChange(id int64, e event) operation {
	return func(ctx context.Context, tx pgx.Tx) error {
		if err := teams.BotPermissions(ctx, tx, e.ChatID, e.Date, id, e.Allowed, e.CanSend || e.Allowed); err != nil {
			return err
		}
		if !e.ResetWelcome {
			return nil
		}
		// BotPermissions holds the chat lock. A promotion can finish before
		// the original join but cannot identify or replace the inviter.
		tag, err := tx.Exec(ctx, `UPDATE telegram_unbound_bot
			SET inviter_id=nullif($2::bigint,0),membership_time=$3,membership_update=$4
			WHERE chat_id=$1 AND (membership_time,membership_update)<($3,$4)
			AND NOT EXISTS (SELECT FROM team WHERE chat_id=$1)`, e.ChatID, e.UserID, e.Date, id)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE telegram_setup_hint SET welcome_key=NULL, retry_blocked=true,
			status=CASE WHEN status='PENDING' THEN 'FAILED' ELSE status END
			WHERE chat_id=$1 AND welcome_key IS NOT NULL AND status<>'FAILED'`, e.ChatID); err != nil {
			return err
		}
		if err := cancelUnboundHints(ctx, tx, e.ChatID); err != nil || e.UserID == 0 {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO telegram_setup_hint(update_id,chat_id,recipient_id,group_title,reason,welcome_key)
			SELECT $1,$2,$3,$4,'WELCOME',gen_random_uuid()
			WHERE EXISTS (SELECT FROM app_user WHERE telegram_user_id=$3 AND can_dm)
			ON CONFLICT DO NOTHING`, id, e.ChatID, e.UserID, e.GroupTitle)
		return err
	}
}

func isSetupButton(data string) bool { return strings.HasPrefix(data, "s:") }

const (
	staleWelcome = "Эта кнопка больше не действует. Откройте последнее приглашение в личке с Quizzy."
	retrySetup   = "Не удалось проверить права. Попробуйте подключить команду ещё раз."
	botSetupHelp = "Назначьте Quizzy администратором и разрешите отправлять сообщения. Затем нажмите «Подключить команду» ещё раз."
)

// Check the address before any Telegram lookups, and again under the
// chat lock after them. An old greeting is never a recovery command.
func currentWelcome(ctx context.Context, db interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, e event, key string) (bool, error) {
	var valid bool
	err := db.QueryRow(ctx, `SELECT EXISTS (SELECT FROM telegram_setup_hint
		WHERE chat_id=$1 AND message_id=$2 AND welcome_key=$3 AND status='SENT' AND recipient_id=$4)
		AND NOT EXISTS (SELECT FROM team WHERE chat_id=$1)
		AND EXISTS (SELECT FROM telegram_unbound_bot WHERE chat_id=$1 AND inviter_id=$4)
		AND NOT EXISTS (SELECT FROM telegram_inbox i JOIN telegram_unbound_bot b ON b.chat_id=$1
			WHERE i.kind='bot' AND i.status<>'DONE' AND (i.payload->>'ChatID')::bigint=$1
				AND i.payload->>'ResetWelcome'='true'
				AND ((i.payload->>'Date')::bigint,i.update_id)>(b.membership_time,b.membership_update))`,
		e.ChatID, e.MessageID, key, e.UserID).Scan(&valid)
	return valid, err
}

func (s Updates) prepareWelcome(ctx context.Context, e event) (callbackPlan, error) {
	key, err := uuid.Parse(e.Data[2:])
	if err != nil || len(e.Data) != 34 || e.ChatID != e.UserID || e.UserID <= 0 {
		return callbackPlan{rejection: staleWelcome}, nil
	}
	// The private chat ID is the actor, never the group to grant.
	err = s.Pool.QueryRow(ctx, `SELECT chat_id FROM telegram_setup_hint
		WHERE welcome_key=$1 AND recipient_id=$2 AND message_id=$3 AND status='SENT'`,
		key.String(), e.UserID, e.MessageID).Scan(&e.ChatID)
	if errors.Is(err, pgx.ErrNoRows) {
		return callbackPlan{rejection: staleWelcome}, nil
	}
	if err != nil {
		return callbackPlan{}, err
	}
	ok, err := currentWelcome(ctx, s.Pool, e, key.String())
	if err != nil || !ok {
		return callbackPlan{rejection: staleWelcome}, err
	}
	plan, err := s.Teams.PrepareFirstSetup(ctx, e.ChatID, e.UserID)
	switch {
	case errors.Is(err, teams.ErrRoleRequired):
		return callbackPlan{rejection: "Подключить команду может только владелец или администратор этой группы."}, nil
	case errors.Is(err, teams.ErrBotRights):
		return callbackPlan{rejection: botSetupHelp}, nil
	case errors.Is(err, teams.ErrNotFound), errors.Is(err, teams.ErrChatConflict):
		return callbackPlan{rejection: staleWelcome}, nil
	case err != nil:
		return callbackPlan{rejection: retrySetup}, nil
	}
	return callbackPlan{setup: &plan, setupChatID: e.ChatID, welcomeKey: key.String()}, nil
}

func applyWelcome(ctx context.Context, tx pgx.Tx, id int64, p callbackPlan, e event) (string, error) {
	ok, err := currentWelcome(ctx, tx, e, p.welcomeKey)
	if err != nil || !ok {
		return staleWelcome, err
	}
	if _, err := p.setup.Apply(ctx, tx); errors.Is(err, teams.ErrBotRights) {
		return botSetupHelp, nil
	} else if err != nil {
		return "", err
	}
	return setupHints["CONNECTED"], queueSetupHint(id, e.ChatID, e.UserID, "CONNECTED", "PENDING")(ctx, tx)
}
