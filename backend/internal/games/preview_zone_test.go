package games_test

import (
	"strings"
	"testing"

	"github.com/LedLimon/quizzy/backend/internal/testutil"
)

func TestSchedulePreservesGameZone(t *testing.T) {
	s := setupGames(t)
	id := createGame(t, s, command(draftBody)).Game.ID
	publish(t, s, confirm(preview(t, s, id), id))
	execGameSQL(t, s, "UPDATE team SET time_zone='Asia/Yekaterinburg', city='Екатеринбург' WHERE id=$1", testutil.North)
	next := createGame(t, s, command(strings.Replace(draftBody, "Кино", "Новая", 1))).Game.ID
	p := preview(t, s, next)
	if len(p.Games) != 2 || p.AsOf == nil || p.PinSize == nil || p.PinSize.Used != len([]rune(p.PinText)) {
		t.Fatal("incomplete preview or incorrect rich size")
	}
	for _, g := range p.Games {
		want := map[string]string{id: "Санкт-Петербург", next: "Екатеринбург"}[g.ID]
		if g.City == nil || *g.City != want {
			t.Errorf("game %s lost its original city %s", g.ID, want)
		}
	}
	for _, want := range []string{"01.01 00:30 · Кино", "Europe/Moscow", "Asia/Yekaterinburg"} {
		if !strings.Contains(p.PinText, want) {
			t.Errorf("missing %q in mixed-zone pin %s", want, p.PinText)
		}
	}
}
