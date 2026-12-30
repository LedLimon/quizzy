package telegram

import (
	"bytes"
	"image/jpeg"
	"strings"
	"testing"
)

func TestPinCovers(t *testing.T) {
	for _, tc := range []struct{ organizer, city, icon, key string }{
		{"60 секунд", "", "", "club60"},
		{" ШЕЙКЕР  квиз ", "", "", "shakerquiz"},
		{"Shaker Quiz", "", "", "shakerquiz"},
		{"Сквиз", "", "", "squiz"},
		{"Squiz", "", "", "squiz"},
		{"Эйнштейн Party", "", "", "albertparty"},
		{"Эйнштейн Пати", "", "", "albertparty"},
		{"Лига Индиго", "", "", "ligaindigo"},
		{"Квиз, плиз!", "", "", "quizplease"},
		{"Jack Quiz", "СПб", "", "jackquiz"},
		{"Jack Quiz", "Санкт-Петербург", "", "jackquiz"},
		{"Jack Quiz", "Москва", "", "bulb"},
		{"Squiz Junior", "", "", "bulb"},
		{"", "", "../../other", "bulb"},
		{"60 секунд", "", "bulb", "bulb"},
		{"60 секунд", "", "timer", "timer"},
		{"60 секунд", "", "music", "music"},
		{"60 секунд", "", "books", "books"},
		{"60 секунд", "", "film", "film"},
		{"60 секунд", "", "microphone", "microphone"},
	} {
		key := pinCover(PinGame{Organizer: tc.organizer, City: tc.city, Icon: tc.icon})
		if key != tc.key {
			t.Errorf("%+v: got %q", tc, key)
		}
		data, err := pinCovers.ReadFile("covers/" + key + ".jpg")
		if err != nil {
			t.Fatal(err)
		}
		info, err := jpeg.DecodeConfig(bytes.NewReader(data))
		if err != nil || info.Width != 960 || info.Height != 240 {
			t.Errorf("%s: invalid header, %v", key, err)
		}
	}
}

func TestPinCoverBudgetAndLabels(t *testing.T) {
	schedule := pinTestSchedule(52)
	for i := range schedule.Games {
		g := &schedule.Games[i]
		g.Organizer = "60 секунд"
		if i%2 == 0 {
			g.Icon = "film"
		}
	}
	first := &schedule.Games[0]
	first.Main, first.Reserve, first.AvailableSeats = nil, nil, first.Capacity
	schedule.Games[50].Icon = ""
	schedule.Games[50].Organizer = "Squiz"
	payload := mustRenderPin(t, schedule, PinRich)
	if len(pinTestRows(t, payload, PinRich)) != 53 || payload.Cards[49].Cover == "" || payload.Cards[50].Cover != "" ||
		!strings.Contains(payload.PreviewText, "Свободных мест · 2") || !strings.Contains(payload.PreviewText, "60 секунд · Квиз 1") ||
		!strings.Contains(payload.PreviewText, "Squiz · Квиз 51") {
		t.Fatal("lost artwork, identity, seats or buttons at media limit")
	}
	schedule.Games = schedule.Games[1:2]
	payload = mustRenderPin(t, schedule, PinText)
	if !strings.HasPrefix(payload.PreviewText, "60 секунд · Квиз 2") || payload.ReplyMarkup.Rows[0][0].Text != "В резерв" {
		t.Fatal("missing organizer or ambiguous text button")
	}
}
