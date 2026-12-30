package telegram

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/LedLimon/quizzy/backend/internal/diagnostics"
	"github.com/LedLimon/quizzy/backend/internal/teams"
)

type Updates struct {
	Pool       *pgxpool.Pool
	Client     Client
	Teams      teams.Connector
	MiniAppURL string
}

type message struct {
	ID          int64  `json:"message_id"`
	Date        int64  `json:"date"`
	Chat        chat   `json:"chat"`
	From        user   `json:"from"`
	SenderChat  *chat  `json:"sender_chat"`
	Text        string `json:"text"`
	MigrateTo   int64  `json:"migrate_to_chat_id"`
	MigrateFrom int64  `json:"migrate_from_chat_id"`

	ForwardOrigin json.RawMessage `json:"forward_origin"`
	ReplyTo       *message        `json:"reply_to_message"`
	Markup        PinKeyboard     `json:"reply_markup"`
}

type memberChange struct {
	From user   `json:"from"`
	Chat chat   `json:"chat"`
	Date int64  `json:"date"`
	Old  member `json:"old_chat_member"`
	New  member `json:"new_chat_member"`
}

type update struct {
	ID       *int64   `json:"update_id"`
	Message  *message `json:"message"`
	Callback *struct {
		ID      string  `json:"id"`
		From    user    `json:"from"`
		Message message `json:"message"`
		Data    string  `json:"data"`
	} `json:"callback_query"`
	Member *memberChange `json:"chat_member"`
	Bot    *memberChange `json:"my_chat_member"`
}

// Persist only the fields needed for dispatch. In particular, never keep the
// original message text, chat history or the contents of a callback message.
type event struct {
	ChatID       int64
	UserID       int64  `json:",omitempty"`
	NewChatID    int64  `json:",omitempty"`
	Date         int64  `json:",omitempty"`
	Allowed      bool   `json:",omitempty"`
	CanSend      bool   `json:",omitempty"`
	GroupTitle   string `json:",omitempty"`
	ResetWelcome bool   `json:",omitempty"`
	FirstOnly    bool   `json:",omitempty"`
	CallbackID   string `json:",omitempty"`
	MessageID    int64  `json:",omitempty"`
	Data         string `json:",omitempty"`
	Answer       string `json:",omitempty"`
	FirstName    string `json:",omitempty"`
	MemberName   string `json:",omitempty"`

	OfferReview *offerReview `json:",omitempty"`
}

func (c Client) classify(u update) (string, event) {
	switch {
	case u.Callback != nil:
		q := u.Callback
		if q.ID != "" && !strings.ContainsRune(q.ID, 0) {
			// Inaccessible messages have date=0, even when both IDs survive.
			// Keep just the query ID for malformed buttons so they still get an answer.
			m := q.Message
			validChat := m.Chat.group()
			if isSetupButton(q.Data) {
				validChat = m.Chat.Type == "private" && m.Chat.ID == q.From.ID
			}
			if q.From.IsBot || q.From.ID <= 0 || !validChat || m.ID <= 0 || m.Date <= 0 ||
				!m.From.IsBot || m.From.ID != c.BotID || c.BotID <= 0 || m.SenderChat != nil ||
				len(q.Data) == 0 || len(q.Data) > 64 || strings.ContainsRune(q.Data, 0) {
				return "callback", event{CallbackID: q.ID}
			}
			return "callback", event{ChatID: m.Chat.ID, UserID: q.From.ID, CallbackID: q.ID,
				MessageID: m.ID, Date: m.Date, Data: q.Data}
		}
	case u.Message != nil && u.Message.Chat.Type == "private":
		m := u.Message
		fields := strings.Fields(m.Text)
		if m.From.ID > 0 && m.From.ID == m.Chat.ID && !m.From.IsBot && m.SenderChat == nil && len(fields) > 0 &&
			(fields[0] == "/start" || c.Username != "" && strings.EqualFold(fields[0], "/start@"+c.Username)) {
			return "start", event{ChatID: m.Chat.ID, FirstName: strings.TrimSpace(m.From.FirstName)}
		}
	case u.Message != nil && u.Message.Chat.group():
		m := u.Message
		switch {
		case m.MigrateTo < 0 && m.Chat.Type == "group":
			return "migrate", event{ChatID: m.Chat.ID, NewChatID: m.MigrateTo}
		case m.MigrateFrom < 0 && m.Chat.Type == "supergroup":
			return "migrate", event{ChatID: m.MigrateFrom, NewChatID: m.Chat.ID}
		case m.From.ID > 0 && !m.From.IsBot && m.SenderChat == nil:
			cmd := strings.TrimSpace(m.Text)
			if cmd == "/setup" || (c.Username != "" && strings.EqualFold(cmd, "/setup@"+c.Username)) {
				return "setup", event{ChatID: m.Chat.ID, UserID: m.From.ID}
			}
			return c.reviewOfferCommand(m)
		}
	case u.Bot != nil && u.Bot.Chat.group() && u.Bot.Date > 0:
		b := u.Bot
		if b.New.User.ID == c.BotID && c.BotID > 0 && b.New.User.IsBot {
			present, err := b.New.present()
			if err != nil {
				return "", event{}
			}
			// A fresh join can overtake its preceding removal. Either edge
			// ends the previous invitation, but a promotion does not.
			wasPresent, oldErr := b.Old.present()
			joined := oldErr == nil && !wasPresent && b.Old.User.ID == c.BotID && b.Old.User.IsBot
			var inviter int64
			if joined && !b.From.IsBot && b.From.ID > 0 {
				inviter = b.From.ID
			}
			return "bot", event{ChatID: b.Chat.ID, Date: b.Date, UserID: inviter, Allowed: b.New.canDeliver(),
				CanSend: b.New.canSendIn(b.Chat), ResetWelcome: !present || joined,
				GroupTitle: strings.ReplaceAll(b.Chat.Title, "\x00", "")}
		}
	case u.Member != nil && u.Member.Chat.group() && u.Member.Date > 0:
		m := u.Member
		if present, err := m.New.present(); err == nil && m.New.User.ID > 0 && !m.New.User.IsBot {
			e := event{ChatID: m.Chat.ID, UserID: m.New.User.ID, Date: m.Date}
			if !present {
				return "depart", e
			}
			// A promotion or change of restrictions is not a new membership.
			if wasPresent, err := m.Old.present(); err == nil && !wasPresent && m.Old.User.ID == m.New.User.ID {
				e.MemberName = strings.TrimSpace(m.New.User.FirstName + " " + m.New.User.LastName)
				if strings.ContainsRune(e.MemberName, 0) {
					e.MemberName = ""
				}
				return "join", e
			}
		}
	}
	return "", event{}
}

var invalidUpdate = errors.New("invalid update")

func (s Updates) save(ctx context.Context, u update) error {
	if u.ID == nil || *u.ID < 0 {
		return invalidUpdate
	}
	kind, e := s.Client.classify(u)
	if kind == "" {
		return nil
	}
	payload, err := json.Marshal(e)
	if err != nil {
		return err
	}
	const insert = `INSERT INTO telegram_inbox(update_id,kind,payload)
		VALUES ($1,$2,$3) ON CONFLICT (update_id) DO NOTHING`
	if kind == "setup" {
		// Record the command's intent at arrival. If a button wins while
		// /setup is queued or being checked, that command must not become
		// a second confirmation or a recovery on the newly created team.
		_, err = s.Pool.Exec(ctx, `INSERT INTO telegram_inbox(update_id,kind,payload)
			SELECT $1,'setup',$2::jsonb || jsonb_build_object('FirstOnly',EXISTS (
				SELECT FROM telegram_setup_hint WHERE chat_id=$3 AND welcome_key IS NOT NULL AND status<>'FAILED'
			)) ON CONFLICT (update_id) DO NOTHING`, *u.ID, payload, e.ChatID)
		return err
	}
	if kind == "callback" {
		// Redelivery of an answered query can only queue its original reply.
		// A live lease, a changed event or another update kind is never replaced.
		fingerprint := payload
		if e.Date == 0 {
			// A rejected button keeps only its query ID in the inbox. Distinguish
			// different invalid presses without persisting the rejected content.
			fingerprint, err = json.Marshal(u.Callback)
			if err != nil {
				return err
			}
		}
		hash := sha256.Sum256(fingerprint)
		_, err = s.Pool.Exec(ctx, `
			INSERT INTO telegram_inbox AS i(update_id,kind,payload,callback_fingerprint)
			VALUES ($1,'callback',$2,$3)
			ON CONFLICT (update_id) DO UPDATE SET status='PENDING',run_at=now(),processed_at=NULL,
				payload=jsonb_build_object('CallbackID',excluded.payload->>'CallbackID','Answer',i.callback_answer)
			WHERE i.status='DONE' AND i.callback_fingerprint=excluded.callback_fingerprint
				AND i.callback_answer IS NOT NULL`, *u.ID, payload, hash[:])
		return err
	}
	if kind == "migrate" || kind == "depart" || kind == "join" {
		return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
			tag, err := tx.Exec(ctx, insert, *u.ID, kind, payload)
			if err != nil || tag.RowsAffected() == 0 {
				return err
			}
			if kind == "migrate" {
				return teams.LockMigration(ctx, tx, e.ChatID, e.NewChatID)
			}
			_, err = teams.LockMembership(ctx, tx, e.ChatID)
			return err
		})
	}
	_, err = s.Pool.Exec(ctx, insert, *u.ID, kind, payload)
	return err
}

// When terminating TLS at the proxy, overwrite X-Forwarded-Proto there
// and restrict direct access to the backend.
func (s Updates) Webhook(secret string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		values := r.Header.Values("X-Telegram-Bot-Api-Secret-Token")
		if (r.TLS == nil && r.Header.Get("X-Forwarded-Proto") != "https") || secret == "" || len(values) != 1 ||
			subtle.ConstantTimeCompare([]byte(values[0]), []byte(secret)) != 1 {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		var u update
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
		if err != nil || json.Unmarshal(body, &u) != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		err = s.save(r.Context(), u)
		switch {
		case errors.Is(err, invalidUpdate):
			w.WriteHeader(http.StatusBadRequest)
		case err != nil:
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			w.WriteHeader(http.StatusOK)
		}
	}
}

// Confirm an update only by the next getUpdates after its insert committed.
// On restart ask for all unconfirmed updates, including a partially saved batch.
func (s Updates) Poll(ctx context.Context) {
	var offset int64
	for ctx.Err() == nil {
		var err error
		offset, err = s.pollOnce(ctx, offset)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			diagnostics.Failure("", "poll", err)
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
			}
		}
	}
}

func (s Updates) pollOnce(ctx context.Context, offset int64) (int64, error) {
	batch, err := s.Client.poll(ctx, offset)
	if err != nil {
		return offset, err
	}
	// An empty response has already confirmed the previous batch. Do not
	// keep a high offset indefinitely: Telegram can reset IDs after a week.
	var next int64
	for _, u := range batch {
		if err := s.save(ctx, u); err != nil {
			return offset, err
		}
		next = max(next, *u.ID+1)
	}
	return next, nil
}
