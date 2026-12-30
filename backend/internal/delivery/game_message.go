package delivery

import (
	"fmt"
	"html"
	"strings"

	"github.com/LedLimon/quizzy/backend/internal/telegramtext"
)

type noticeRecipient struct {
	name  string
	user  int64
	guest bool
}

type noticeLine struct {
	prefix, value string
	previous      string
	changed       bool
}

type gameMessage struct {
	prefix, title, when string
	lines               []noticeLine
	footer, link        string
}

func (m *gameMessage) add(prefix, value string) {
	m.lines = append(m.lines, noticeLine{prefix: prefix, value: value})
}

// Keep both ends so that numbered names and addresses with a common prefix
// remain distinguishable. Only plain values are shortened, never HTML or IDs.
func noticeLabel(value string, limit int) string {
	r := []rune(value)
	if len(r) > limit {
		value = string(r[:limit/2]) + "…" + string(r[len(r)-(limit-1)/2:])
	}
	return escapeLabel(value)
}

func (l noticeLine) render(limit int) string {
	value := noticeLabel(l.value, limit)
	if !l.changed {
		return l.prefix + value
	}
	old := noticeLabel(l.previous, limit)
	if old == value {
		// The change fell in the elided middle. Show the first difference
		// with a little shared context instead of two identical snippets.
		a, b := []rune(l.previous), []rune(l.value)
		i := 0
		for i < len(a) && i < len(b) && a[i] == b[i] {
			i++
		}
		start := max(0, i-limit/4)
		old = noticeLabel("…"+string(a[start:]), limit)
		value = noticeLabel("…"+string(b[start:]), limit)
	}
	return l.prefix + old + " → " + value
}

func rosterLine(people []noticeRecipient, limit int) string {
	labels := make([]string, len(people))
	for i, p := range people {
		label := noticeLabel(p.name, limit)
		if p.guest {
			label += " · легионер"
		} else if p.user > 0 {
			label = fmt.Sprintf(`<a href="tg://user?id=%d">%s</a>`, p.user, label)
		}
		labels[i] = label
	}
	return strings.Join(labels, ", ")
}

func (m gameMessage) render(main, reserve []noticeRecipient) (string, error) {
	// Even a single character and the separators must fit for every person.
	if len(main)+len(reserve) > telegramtext.Limit/2 {
		return "", ErrMessageTooLong
	}
	// Compact secondary details first, then names. Each pass keeps every
	// recipient, change, date, status, and the original schedule link.
	for _, size := range []struct{ field, name int }{
		{256, 256}, {96, 256}, {96, 128}, {96, 64}, {80, 24}, {80, 8}, {80, 4},
	} {
		lines := []string{fmt.Sprintf("%s<b>%s</b> · %s", m.prefix, noticeLabel(m.title, size.field), m.when)}
		for _, line := range m.lines {
			lines = append(lines, line.render(size.field))
		}
		if len(main) > 0 {
			lines = append(lines, "Состав: "+rosterLine(main, size.name))
		}
		if len(reserve) > 0 {
			lines = append(lines, "Резерв: "+rosterLine(reserve, size.name))
		}
		if m.footer != "" {
			lines = append(lines, m.footer)
		}
		lines = append(lines, fmt.Sprintf(`<a href="%s">Открыть расписание</a>`, html.EscapeString(m.link)))
		text := strings.Join(lines, "\n")
		if telegramtext.HTMLLength(text) <= telegramtext.Limit {
			return text, nil
		}
	}
	return "", ErrMessageTooLong
}
