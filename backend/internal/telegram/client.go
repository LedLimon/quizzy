package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/LedLimon/quizzy/backend/internal/teams"
)

const allowedUpdates = `["message","callback_query","chat_member","my_chat_member"]`

type Client struct {
	Membership
	Username string
	BotID    int64
}

func decimal(id int64) string { return strconv.FormatInt(id, 10) }

// Retain only the code, pause and known category of a Bot API rejection.
type rejection struct {
	code, retryAfter int
	reason           rejectionKind
}

func (*rejection) Error() string { return "Telegram request rejected" }

type rejectionKind int

const (
	otherRejection rejectionKind = iota
	unchangedMessage
	missingEditTarget
	missingRights
	missingChat
)

// Only retain known Bot API diagnostics. In particular a generic 400 or a
// message we cannot edit is not evidence that a post was deleted.
func rejectionReason(description string) rejectionKind {
	reason := strings.TrimPrefix(strings.ToLower(description), "bad request: ")
	if reason == "message is not modified" || strings.HasPrefix(reason, "message is not modified: ") {
		return unchangedMessage
	}
	switch reason {
	case "chat not found":
		return missingChat
	case "message to edit not found":
		return missingEditTarget
	case "not enough rights to pin a message", "not enough rights to pin a message in the chat",
		"not enough rights to send text messages to the chat", "chat_admin_required", "chat_write_forbidden",
		"not enough rights to send messages", "not enough rights to send messages to the chat":
		return missingRights
	}
	return otherRejection
}

// Never propagate transport errors, response text or redirect the token.
func (m Membership) call(ctx context.Context, method string, form url.Values, result any, timeout time.Duration) error {
	if m.Token == "" {
		return unavailable
	}
	// Recheck queued work even if the group list changed after admission.
	if m.TestChatIDs != nil && form.Has("chat_id") {
		id, err := strconv.ParseInt(form.Get("chat_id"), 10, 64)
		if err != nil || !m.TestChatIDs[id] {
			return unavailable
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.telegram.org/bot"+m.Token+"/"+method, strings.NewReader(form.Encode()))
	if err != nil {
		return unavailable
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	client := http.Client{Transport: m.Transport, Timeout: timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return unavailable
	}
	defer resp.Body.Close()
	var reply struct {
		OK          *bool           `json:"ok"`
		Result      json.RawMessage `json:"result"`
		Code        int             `json:"error_code"`
		Description string          `json:"description"`
		Parameters  struct {
			RetryAfter int `json:"retry_after"`
		} `json:"parameters"`
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil || json.Unmarshal(body, &reply) != nil || reply.OK == nil {
		return unavailable
	}
	if !*reply.OK && reply.Code >= 400 && reply.Code < 500 && (resp.StatusCode == reply.Code || resp.StatusCode == http.StatusOK) {
		return &rejection{reply.Code, reply.Parameters.RetryAfter, rejectionReason(reply.Description)}
	}
	if resp.StatusCode != http.StatusOK || !*reply.OK || len(reply.Result) == 0 || string(reply.Result) == "null" {
		return unavailable
	}
	if result != nil && json.Unmarshal(reply.Result, result) != nil {
		return unavailable
	}
	return nil
}

func (c *Client) Configure(ctx context.Context, webhookURL, secret string) error {
	var me user
	if c.call(ctx, "getMe", nil, &me, 5*time.Second) != nil || !me.IsBot || me.ID <= 0 ||
		!strings.EqualFold(me.Username, c.Username) {
		return errors.New("cannot verify configured Telegram bot")
	}
	c.BotID, c.Username = me.ID, me.Username
	if webhookURL == "" {
		var info struct {
			URL string `json:"url"`
		}
		if c.call(ctx, "getWebhookInfo", nil, &info, 5*time.Second) != nil || info.URL != "" {
			return errors.New("polling requires a bot without a webhook")
		}
		return nil
	}
	form := url.Values{"url": {webhookURL}, "allowed_updates": {allowedUpdates}, "secret_token": {secret}}
	var ok bool
	if secret == "" || c.call(ctx, "setWebhook", form, &ok, 10*time.Second) != nil || !ok {
		return errors.New("cannot register Telegram webhook")
	}
	return nil
}

type chat struct {
	ID          int64  `json:"id"`
	Type        string `json:"type"`
	Title       string `json:"title"`
	Permissions struct {
		CanSend bool `json:"can_send_messages"`
	} `json:"permissions"`
}

func (g chat) group() bool {
	return g.ID < 0 && (g.Type == "group" || g.Type == "supergroup")
}

func (c Client) CheckSetup(ctx context.Context, chatID, actorID int64) (teams.SetupInfo, error) {
	var g chat
	if c.call(ctx, "getChat", url.Values{"chat_id": {decimal(chatID)}}, &g, 4*time.Second) != nil ||
		g.ID != chatID || g.Title == "" {
		return teams.SetupInfo{}, unavailable
	}
	if !g.group() {
		return teams.SetupInfo{}, teams.ErrRoleRequired
	}
	bot, err := c.lookup(ctx, chatID, c.BotID)
	if err != nil {
		return teams.SetupInfo{}, err
	}
	if !bot.User.IsBot || !bot.canSendIn(g) {
		return teams.SetupInfo{}, teams.ErrBotCannotSend
	}
	if !bot.canDeliver() {
		return teams.SetupInfo{}, teams.ErrBotRights
	}
	actor, err := c.lookup(ctx, chatID, actorID)
	if err != nil {
		return teams.SetupInfo{}, err
	}
	if actor.User.IsBot || (actor.Status != "administrator" && actor.Status != "creator") {
		return teams.SetupInfo{}, teams.ErrRoleRequired
	}
	name := strings.TrimSpace(actor.User.FirstName + " " + actor.User.LastName)
	if name == "" {
		return teams.SetupInfo{}, unavailable
	}
	return teams.SetupInfo{Title: g.Title, Name: name, Username: actor.User.Username}, nil
}

func (c Client) poll(ctx context.Context, offset int64) ([]update, error) {
	form := url.Values{"offset": {decimal(offset)}, "timeout": {"25"}, "limit": {"20"}, "allowed_updates": {allowedUpdates}}
	var batch []update
	err := c.call(ctx, "getUpdates", form, &batch, 35*time.Second)
	return batch, err
}
