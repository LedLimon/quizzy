package telegram

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/LedLimon/quizzy/backend/internal/teams"
)

const welcomeText = "👋 Привет! Я Quizzy. Помогу публиковать расписание квизов, собирать состав и вести резерв.\n\n" +
	"Чтобы начать, владельцу или администратору этой группы нужно подключить команду."

func (s Updates) prepareBotChange(ctx context.Context, id int64, e event) (operation, error) {
	// A regular member normally inherits chat permissions. The short chat
	// in my_chat_member need not include them. Never delay revocation on
	// a connected team for a network check needed only for a greeting.
	canSend := e.CanSend || e.Allowed
	if e.CheckSend {
		var check bool
		err := s.Pool.QueryRow(ctx, `SELECT NOT EXISTS (SELECT FROM team WHERE chat_id=$1)
			AND NOT EXISTS (SELECT FROM telegram_unbound_bot WHERE chat_id=$1 AND (event_time,update_id)>=($2,$3))
			AND NOT EXISTS (SELECT FROM telegram_chat_migration WHERE old_chat_id=$1)`,
			e.ChatID, e.Date, id).Scan(&check)
		if err != nil {
			return nil, err
		}
		if check {
			var g chat
			err := s.Client.call(ctx, "getChat", url.Values{"chat_id": {decimal(e.ChatID)}}, &g, 4*time.Second)
			var rejected *rejection
			if err != nil && (!errors.As(err, &rejected) || rejected.code == 429) {
				return nil, err
			}
			canSend = err == nil && g.group() && g.ID == e.ChatID && g.Permissions.CanSend
		}
	}
	return func(ctx context.Context, tx pgx.Tx) error {
		if err := teams.BotPermissions(ctx, tx, e.ChatID, e.Date, id, e.Allowed, canSend); err != nil {
			return err
		}
		// BotPermissions holds the same chat lock as the first setup. Only
		// its winning observation can queue or invalidate this invitation.
		var current bool
		err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT FROM telegram_unbound_bot
			WHERE chat_id=$1 AND event_time=$2 AND update_id=$3)
			AND NOT EXISTS (SELECT FROM team WHERE chat_id=$1)`, e.ChatID, e.Date, id).Scan(&current)
		if err != nil || !current {
			return err
		}
		if e.ResetWelcome {
			if _, err := tx.Exec(ctx, `UPDATE telegram_setup_hint SET welcome_key=NULL, retry_blocked=true,
				status=CASE WHEN status='PENDING' THEN 'FAILED' ELSE status END
				WHERE chat_id=$1 AND welcome_key IS NOT NULL AND status<>'FAILED'`, e.ChatID); err != nil {
				return err
			}
		}
		if !canSend {
			return cancelUnboundHints(ctx, tx, e.ChatID)
		}
		_, err = tx.Exec(ctx, `INSERT INTO telegram_setup_hint(update_id,chat_id,reason,welcome_key)
			VALUES ($1,$2,'WELCOME',gen_random_uuid()) ON CONFLICT DO NOTHING`, id, e.ChatID)
		return err
	}, nil
}

func isSetupButton(data string) bool { return strings.HasPrefix(data, "s:") }

const (
	staleWelcome = "Эта кнопка больше не действует. Используйте актуальное приветствие или /setup."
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
		WHERE chat_id=$1 AND message_id=$2 AND welcome_key=$3 AND status='SENT')
		AND NOT EXISTS (SELECT FROM team WHERE chat_id=$1)
		AND NOT EXISTS (SELECT FROM telegram_inbox i JOIN telegram_unbound_bot b ON b.chat_id=$1
			WHERE i.kind='bot' AND i.status<>'DONE' AND (i.payload->>'ChatID')::bigint=$1
				AND i.payload->>'ResetWelcome'='true'
				AND ((i.payload->>'Date')::bigint,i.update_id)>(b.event_time,b.update_id))`,
		e.ChatID, e.MessageID, key).Scan(&valid)
	return valid, err
}

func (s Updates) prepareWelcome(ctx context.Context, e event) (callbackPlan, error) {
	key, err := uuid.Parse(e.Data[2:])
	if err != nil || len(e.Data) != 34 {
		return callbackPlan{rejection: staleWelcome}, nil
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
	return callbackPlan{setup: &plan, welcomeKey: key.String()}, nil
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
	return setupHints["CONNECTED"], queueSetupHint(id, e.ChatID, "CONNECTED", "PENDING")(ctx, tx)
}
