package testutil

import (
	"net/url"
	"strconv"
	"time"

	initdata "github.com/telegram-mini-apps/init-data-golang"
)

const BotToken = "synthetic-bot-secret"

func SignedLaunch(user, team string, date time.Time) string {
	fields := map[string]string{"query_id": "synthetic-query", "chat_instance": "-1000000000002"}
	if team != "" {
		fields["start_param"] = team
	}
	if user != "" {
		fields["user"] = user
	}
	values := url.Values{"auth_date": {strconv.FormatInt(date.Unix(), 10)}, "hash": {initdata.Sign(fields, BotToken, date)}}
	for k, v := range fields {
		values.Set(k, v)
	}
	return values.Encode()
}
