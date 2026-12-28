package telegram

import (
	"context"
	"errors"
	"net/url"
	"time"

	"github.com/LedLimon/quizzy/backend/internal/delivery"
)

func (c Client) SendNotification(ctx context.Context, chatID int64, text string) (int64, error) {
	var sent message
	err := c.call(ctx, "sendMessage", url.Values{
		"chat_id": {decimal(chatID)}, "text": {text}, "parse_mode": {"HTML"},
		"link_preview_options": {`{"is_disabled":true}`},
	}, &sent, 10*time.Second)
	if err != nil {
		var rejected *rejection
		if chatID > 0 && errors.As(err, &rejected) && rejected.code == 400 && rejected.reason == missingChat {
			return 0, delivery.ErrAccessDenied
		}
		return 0, deliveryError(err)
	}
	if sent.ID <= 0 || sent.Chat.ID != chatID || sent.From.ID != c.BotID || !sent.From.IsBot {
		return 0, unavailable
	}
	return sent.ID, nil
}
