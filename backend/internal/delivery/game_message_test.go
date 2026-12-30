package delivery

import (
	"fmt"
	"strings"
	"testing"

	"github.com/LedLimon/quizzy/backend/internal/telegramtext"
)

func TestGameMessageLargeReserve(t *testing.T) {
	m := gameMessage{
		prefix: "Изменения в игре ", title: "Знатоки <&>", when: "08.01.2032 20:00",
		link: "https://t.me/quiz_bot/demo?startapp=north",
	}
	common := strings.Repeat("улица ", 50)
	m.lines = []noticeLine{
		{prefix: "Начало: ", previous: "07.01.2032 19:00", value: m.when, changed: true},
		{prefix: "Адрес: ", previous: common + "1" + common, value: common + "2" + common, changed: true},
	}
	reserve := make([]noticeRecipient, 120)
	for i := range reserve {
		reserve[i] = noticeRecipient{user: int64(5000000000 + i), name: strings.Repeat("🎉<&> @stranger ", 20)}
	}
	post, err := m.render([]noticeRecipient{{guest: true, name: "Иван"}}, reserve)
	if err != nil {
		t.Fatal(err)
	}
	if telegramtext.HTMLLength(post) > 4096 || strings.Contains(post, "@stranger") ||
		!strings.Contains(post, "07.01.2032 19:00 → 08.01.2032 20:00") ||
		!strings.Contains(post, "Адрес: …") || !strings.Contains(post, "1улица") || !strings.Contains(post, "2улица") ||
		!strings.Contains(post, "Иван · легионер") || !strings.Contains(post, m.link) {
		t.Fatal(post)
	}
	if strings.Count(post, "tg://user") != len(reserve) {
		t.Fatal("wrong number of mentions")
	}
	for _, p := range reserve {
		if !strings.Contains(post, fmt.Sprintf(`href="tg://user?id=%d"`, p.user)) {
			t.Fatalf("missing mention %d", p.user)
		}
	}
}
