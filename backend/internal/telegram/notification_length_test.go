package telegram_test

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/LedLimon/quizzy/backend/internal/delivery"
	"github.com/LedLimon/quizzy/backend/internal/telegram"
	"github.com/LedLimon/quizzy/backend/internal/testutil"
)

func TestNotificationLength(t *testing.T) {
	for _, size := range []int{4095, 4096, 4097} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			// Two units for the emoji, two escaped characters, newline and link label.
			text := "<b>🎉&lt;&amp;</b>\n" + strings.Repeat("Я", size-6) + `<a href="tg://user?id=5000000003">Я</a>`
			calls := 0
			client := telegram.Client{BotID: 42, Membership: telegram.Membership{
				Token: testutil.BotToken, Transport: botAPI(func(r *http.Request) string {
					calls++
					if r.PostFormValue("text") != text || size > 4096 {
						t.Error("invalid notification reached transport")
					}
					return message("-1", "17")
				}),
			}}
			id, err := client.SendNotification(t.Context(), -1, text)
			if size > 4096 {
				if calls != 0 || !errors.Is(err, delivery.ErrPermanent) || id != 0 {
					t.Fatalf("calls=%d, id=%d, error=%v", calls, id, err)
				}
			} else if calls != 1 || err != nil || id != 17 {
				t.Fatalf("calls=%d, id=%d, error=%v", calls, id, err)
			}
		})
	}
}
