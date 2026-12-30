package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/LedLimon/quizzy/backend/internal/delivery"
	"github.com/LedLimon/quizzy/backend/internal/telegramtext"
)

func (c Client) SendNotification(ctx context.Context, chatID int64, text string) (int64, error) {
	return c.notification(ctx, chatID, text, 0, nil)
}

func (c Client) DeliverOffer(ctx context.Context, chatID int64, m delivery.OfferMessage) (int64, error) {
	keyboard := PinKeyboard{Rows: [][]PinButton{}}
	if m.MessageID == 0 {
		id := strings.ReplaceAll(m.OfferID, "-", "")
		keyboard.Rows = append(keyboard.Rows, []PinButton{
			{Text: "Подтверждаю", CallbackData: "a:" + id},
			{Text: "Не смогу", CallbackData: "d:" + id},
		})
	}
	return c.notification(ctx, chatID, m.Text, m.MessageID, &keyboard)
}

func (c Client) notification(ctx context.Context, chatID int64, text string, editID int64, keyboard *PinKeyboard) (int64, error) {
	if telegramtext.HTMLLength(text) > telegramtext.Limit {
		return 0, delivery.ErrMessageTooLong
	}
	method := "sendMessage"
	form := url.Values{
		"chat_id": {decimal(chatID)}, "text": {text}, "parse_mode": {"HTML"},
		"link_preview_options": {`{"is_disabled":true}`},
	}
	if keyboard != nil {
		data, err := json.Marshal(keyboard)
		if err != nil {
			return 0, delivery.ErrPermanent
		}
		form.Set("reply_markup", string(data))
	}
	if editID > 0 {
		method = "editMessageText"
		form.Set("message_id", decimal(editID))
	}
	var sent message
	err := c.call(ctx, method, form, &sent, 10*time.Second)
	if err != nil {
		var rejected *rejection
		if errors.As(err, &rejected) && rejected.code == 400 && rejected.reason == messageTooLong {
			return 0, delivery.ErrMessageTooLong
		}
		if editID > 0 && errors.As(err, &rejected) && rejected.code == 400 && rejected.reason == unchangedMessage {
			return editID, nil
		}
		if chatID > 0 && errors.As(err, &rejected) && rejected.code == 400 && rejected.reason == missingChat {
			return 0, delivery.ErrAccessDenied
		}
		return 0, deliveryError(err)
	}
	if sent.ID <= 0 || sent.Chat.ID != chatID || sent.From.ID != c.BotID || !sent.From.IsBot ||
		editID > 0 && sent.ID != editID {
		return 0, unavailable
	}
	return sent.ID, nil
}
