// Package telegramtext measures visible Telegram text in UTF-16 code units.
package telegramtext

import (
	"strings"
	"unicode/utf16"

	"golang.org/x/net/html"
)

const Limit = 4096

func Length(text string) int {
	total := 0
	for _, r := range text {
		total += utf16.RuneLen(r)
	}
	return total
}

// HTMLLength counts decoded text nodes, excluding markup and link targets.
func HTMLLength(markup string) int {
	tokens := html.NewTokenizer(strings.NewReader(markup))
	total := 0
	for {
		switch tokens.Next() {
		case html.TextToken:
			total += Length(string(tokens.Text()))
		case html.ErrorToken:
			return total
		}
	}
}

// Shorten takes plain text before HTML escaping.
func Shorten(text string, limit int) string {
	if Length(text) <= limit {
		return text
	}
	remaining := limit - 1 // Reserve one unit for the ellipsis.
	for i, r := range text {
		remaining -= utf16.RuneLen(r)
		if remaining < 0 {
			return strings.TrimSpace(text[:i]) + "…"
		}
	}
	return text
}
