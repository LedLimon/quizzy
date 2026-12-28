package identity

import (
	"encoding/json"
	"net/url"
	"strconv"
	"strings"
	"time"

	initdata "github.com/telegram-mini-apps/init-data-golang"
)

type telegramUser struct {
	ID        int64  `json:"id"`
	FirstName string `json:"first_name"`
	LastName  string `json:"last_name"`
	Username  string `json:"username"`
	IsBot     bool   `json:"is_bot"`
	signature string
}

// Validate the unmodified string. The library uses the wall clock for TTL,
// so check both age and future skew here with the application's clock.
func verify(raw, token string, now time.Time) (telegramUser, string, error) {
	if token == "" || initdata.Validate(raw, token, 0) != nil {
		return telegramUser{}, "", ErrInitData
	}
	values, err := url.ParseQuery(raw)
	if err != nil {
		return telegramUser{}, "", ErrInitData
	}
	for k, v := range values {
		if len(v) != 1 || strings.ContainsAny(k, "=\r\n") || strings.ContainsAny(v[0], "\r\n\x00") {
			return telegramUser{}, "", ErrInitData
		}
	}
	stamp, err := strconv.ParseInt(values.Get("auth_date"), 10, 64)
	if err != nil || stamp < now.Add(-5*time.Minute).Unix() || stamp > now.Add(30*time.Second).Unix() {
		return telegramUser{}, "", ErrInitData
	}
	var user telegramUser
	if json.Unmarshal([]byte(values.Get("user")), &user) != nil || user.ID <= 0 || user.IsBot ||
		strings.TrimSpace(user.FirstName) == "" || strings.ContainsRune(user.FirstName+user.LastName+user.Username, 0) {
		return telegramUser{}, "", ErrInitData
	}
	// Telegram's verified hash identifies this launch even if its query
	// parameters are reordered or percent-encoded differently.
	user.signature = values.Get("hash")
	return user, values.Get("start_param"), nil
}
