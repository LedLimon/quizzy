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
)

type Membership struct {
	Token     string
	Transport http.RoundTripper
}

var unavailable = errors.New("chat membership unavailable")

// IsMember is a read-only Bot API call. Never return the transport error:
// its URL includes the bot token.
func (m Membership) IsMember(ctx context.Context, chatID, userID int64) (bool, error) {
	if m.Token == "" {
		return false, unavailable
	}
	form := url.Values{
		"chat_id": {strconv.FormatInt(chatID, 10)},
		"user_id": {strconv.FormatInt(userID, 10)},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.telegram.org/bot"+m.Token+"/getChatMember", strings.NewReader(form.Encode()))
	if err != nil {
		return false, unavailable
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	client := http.Client{Timeout: 4 * time.Second, Transport: m.Transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return false, unavailable
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false, unavailable
	}
	var reply struct {
		OK     bool `json:"ok"`
		Result struct {
			User struct {
				ID int64 `json:"id"`
			} `json:"user"`
			Status   string `json:"status"`
			IsMember *bool  `json:"is_member"`
		} `json:"result"`
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil || json.Unmarshal(body, &reply) != nil || !reply.OK || reply.Result.User.ID != userID {
		return false, unavailable
	}
	switch reply.Result.Status {
	case "creator", "administrator", "member":
		return true, nil
	case "restricted":
		if reply.Result.IsMember != nil {
			return *reply.Result.IsMember, nil
		}
	case "left", "kicked":
		return false, nil
	}
	return false, unavailable
}
