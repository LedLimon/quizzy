package telegram

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/url"
	"time"

	"github.com/LedLimon/quizzy/backend/internal/delivery"
)

// PinSync uses the publication renderer against a fresh database snapshot.
// The worker rechecks its revision and chat after Prepare, before any I/O.
type PinSync struct {
	Client Client
	Render func(context.Context, string, *string) (PinPayload, error)
}

func (s PinSync) Prepare(ctx context.Context, job delivery.Job) (delivery.Request, error) {
	var event struct{ Reason string }
	if job.Kind != "REFRESH_PIN" || job.ChatID >= 0 || json.Unmarshal(job.Payload, &event) != nil {
		return delivery.Request{}, delivery.ErrPermanent
	}
	payload, err := s.Render(ctx, job.TeamID, job.PublicationID)
	if errors.Is(err, ErrPinOverflow) {
		return delivery.Request{}, delivery.ErrPermanent
	}
	if err != nil {
		return delivery.Request{}, err
	}
	method, form, err := pinForm(job.ChatID, payload)
	if err != nil {
		return delivery.Request{}, err
	}
	hash := sha256.Sum256([]byte(form.Encode()))
	req := delivery.Request{Edit: job.PinMessageID > 0, PinHash: hash[:]}
	if req.Edit {
		method = "editMessageText"
		form.Set("message_id", decimal(job.PinMessageID))
	}
	if !job.PinConfirmed || event.Reason == "repair" {
		req.Pin = func(ctx context.Context, id int64) error {
			var ok bool
			err := s.Client.call(ctx, "pinChatMessage", url.Values{
				"chat_id": {decimal(job.ChatID)}, "message_id": {decimal(id)}, "disable_notification": {"true"},
			}, &ok, 8*time.Second)
			if err != nil {
				return deliveryError(err)
			}
			if !ok {
				return unavailable
			}
			return nil
		}
	}
	if req.Pin == nil && bytes.Equal(job.PinHash, hash[:]) {
		req.Send = func(context.Context) (int64, error) {
			return job.PinMessageID, nil
		}
		return req, nil
	}
	req.Send = func(ctx context.Context) (int64, error) {
		var sent message
		err := s.Client.call(ctx, method, form, &sent, 10*time.Second)
		if err != nil {
			var rejected *rejection
			if req.Edit && errors.As(err, &rejected) && rejected.code == 400 {
				switch rejected.reason {
				case unchangedMessage:
					return job.PinMessageID, nil
				case missingEditTarget:
					return 0, delivery.ErrPinDeleted
				}
			}
			return 0, deliveryError(err)
		}
		if sent.ID <= 0 || sent.Chat.ID != job.ChatID || sent.From.ID != s.Client.BotID || !sent.From.IsBot ||
			(req.Edit && sent.ID != job.PinMessageID) {
			return 0, unavailable
		}
		return sent.ID, nil
	}
	return req, nil
}

func pinForm(chatID int64, payload PinPayload) (string, url.Values, error) {
	form := url.Values{"chat_id": {decimal(chatID)}}
	if payload.RichMessage != nil {
		data, err := json.Marshal(payload.RichMessage)
		form.Set("rich_message", string(data))
		return "sendRichMessage", form, err
	}
	data, err := json.Marshal(payload.ReplyMarkup)
	form.Set("text", payload.Text)
	form.Set("parse_mode", payload.ParseMode)
	form.Set("reply_markup", string(data))
	return "sendMessage", form, err
}

func deliveryError(err error) error {
	var rejected *rejection
	if !errors.As(err, &rejected) {
		return err
	}
	switch rejected.code {
	case 429:
		return &delivery.RateLimit{RetryAfter: time.Duration(rejected.retryAfter) * time.Second}
	case 403:
		return delivery.ErrAccessDenied
	case 400:
		if rejected.reason == missingRights {
			return delivery.ErrAccessDenied
		}
	}
	return delivery.ErrPermanent
}
