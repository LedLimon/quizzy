package telegram

import (
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf16"
	"unicode/utf8"
)

const pinTestURL = "https://t.me/quizzy_probe_bot/schedule?startapp=probe-team-a"

func pinTestSchedule(count int) PinSchedule {
	start := time.Date(2030, 12, 23, 0, 0, 0, 0, time.FixedZone("Team", 3*60*60))
	schedule := PinSchedule{PeriodStart: start, MyGamesURL: pinTestURL}
	for i := range count {
		schedule.Games = append(schedule.Games, PinGame{
			ID:             fmt.Sprintf("10000000-0000-4000-8000-%012x", i+1),
			StartsAt:       start.Add(time.Duration(18+i*10) * time.Hour).UTC(),
			Title:          fmt.Sprintf("Квиз %d 🎲", i+1),
			Status:         "Бронь подтверждена",
			Capacity:       2,
			Main:           []string{"Аня", "Витя"},
			Reserve:        []string{"Саша"},
			ReserveEnabled: true,
			CanJoin:        true,
			CanLeave:       true,
			Details:        []string{"Зал на набережной", "700 ₽/чел."},
		})
	}
	return schedule
}

func mustRenderPin(t *testing.T, schedule PinSchedule, format PinFormat) PinPayload {
	t.Helper()
	payload, err := Render(schedule, format)
	if err != nil {
		t.Fatal(err)
	}
	return payload
}

func pinTestRows(t *testing.T, payload PinPayload, format PinFormat) [][]PinButton {
	t.Helper()
	if format == PinText {
		if payload.ReplyMarkup == nil || payload.RichMessage != nil || payload.ParseMode != "HTML" {
			t.Fatalf("invalid text payload: %#v", payload)
		}
		literal := strings.NewReplacer("<b>", "", "</b>", "").Replace(payload.Text)
		if text := html.UnescapeString(literal); text != payload.PreviewText || len(utf16.Encode([]rune(text))) > 4096 {
			t.Fatalf("text and preview differ or exceed the limit: %q", text)
		}
		return payload.ReplyMarkup.Rows
	}

	if payload.RichMessage == nil || !payload.RichMessage.SkipEntityDetection || payload.ReplyMarkup != nil || payload.Text != "" {
		t.Fatalf("invalid rich payload: %#v", payload)
	}
	var rows [][]PinButton
	var paragraphs []string
	photos := 0
	for i, block := range payload.RichMessage.Blocks {
		switch block.Type {
		case "photo":
			photos++
			card := payload.Cards[len(paragraphs)]
			if card.Cover == "" || block.Photo.Type != "photo" || block.Photo.Media != "attach://"+card.attachment(len(paragraphs)) ||
				payload.RichMessage.Blocks[i+1].Type != "paragraph" {
				t.Fatalf("misplaced cover: %#v", block)
			}
		case "paragraph":
			var text strings.Builder
			for _, part := range block.Text {
				switch p := part.(type) {
				case string:
					text.WriteString(p)
				case map[string]string:
					if p["type"] != "bold" || p["text"] == "" {
						t.Fatalf("invalid formatting: %#v", p)
					}
					text.WriteString(p["text"])
				default:
					t.Fatalf("unexpected rich text: %#v", part)
				}
			}
			if len(payload.Cards[len(paragraphs)].Buttons) > 0 && payload.RichMessage.Blocks[i+1].Type != "buttons" {
				t.Fatal("expected actions directly below game")
			}
			paragraphs = append(paragraphs, text.String())
		case "buttons":
			if block.Align != "center" {
				t.Fatal("buttons not centered")
			}
			rows = append(rows, block.Buttons)
		default:
			t.Fatalf("unexpected rich block: %#v", block)
		}
	}
	if photos > 50 || len(payload.RichMessage.Blocks) > 500 {
		t.Fatal("rich message exceeds block or media limits")
	}
	if text := strings.Join(paragraphs, "\n\n"); text != payload.PreviewText || utf8.RuneCountInString(text) > 32768 {
		t.Fatalf("rich text and preview differ or exceed the limit: %q", text)
	}
	return rows
}

func TestPinRendererSizes(t *testing.T) {
	for _, format := range []PinFormat{PinText, PinRich} {
		for _, count := range []int{0, 1, 2, 3, 7, 14} {
			t.Run(fmt.Sprintf("%s/%d", format, count), func(t *testing.T) {
				schedule := pinTestSchedule(count)
				if count >= 2 {
					start := schedule.PeriodStart
					schedule.Games[1].StartsAt = start.Add(21 * time.Hour).UTC()
					if count == 14 {
						schedule.Games[13].StartsAt = start.AddDate(0, 0, 13).Add(23 * time.Hour).UTC()
					}
				}
				ordered := slices.Clone(schedule.Games)
				slices.Reverse(schedule.Games)
				payload := mustRenderPin(t, schedule, format)
				other := mustRenderPin(t, PinSchedule{schedule.PeriodStart, schedule.MyGamesURL, ordered}, format)
				wire, err := json.Marshal(payload)
				if err != nil {
					t.Fatal(err)
				}
				orderedWire, err := json.Marshal(other)
				if err != nil || string(orderedWire) != string(wire) {
					t.Fatalf("rendering depends on input order: %v", err)
				}
				parts := strings.Split(payload.PreviewText, "\n\n")
				if payload.Compact || count > 0 && !strings.Contains(parts[0], "Пн, 23 декабря · 18:00") {
					t.Fatalf("unexpected layout: %q", payload.PreviewText)
				}
				if payload.Closed != (count == 0) || count == 0 && payload.PreviewText != "Запись закрыта" {
					t.Fatalf("wrong empty period: %q", payload.PreviewText)
				}
				rows := pinTestRows(t, payload, format)
				if len(rows) != count+1 || len(parts) != max(1, count) {
					t.Fatalf("want all %d games and the app link, got %d rows and %d paragraphs", count, len(rows), len(parts))
				}
				for i, game := range ordered {
					if schedule.Games[count-1-i].ID != game.ID {
						t.Fatal("renderer changed the input ordering")
					}
					when := pinDate(game.StartsAt.In(schedule.PeriodStart.Location()), 2030)
					prefix := ""
					if format == PinText && count > 1 {
						prefix = fmt.Sprintf("%d · ", i+1)
					}
					want := prefix + game.Title + "\n📅 " + when + "\nЗал на набережной\n700 ₽/чел.\nБронь подтверждена\nСостав 2/2 · Аня, Витя\nРезерв · 1 · Саша"
					if parts[i] != want {
						t.Fatalf("game %d got %q, want %q", i, parts[i], want)
					}
					if (payload.Cards[i].Cover != "") != (format == PinRich && i == 0) {
						t.Fatal("expected one shared header for identical art in rich mode")
					}
					join, leave := prefix+"В резерв", prefix+"Выписаться"
					id := strings.ReplaceAll(game.ID, "-", "")
					if !slices.Equal(payload.Cards[i].Buttons, []string{join, leave}) ||
						!slices.Equal(rows[i], []PinButton{{Text: join, Style: "success", CallbackData: "j:" + id}, {Text: leave, CallbackData: "l:" + id}}) {
						t.Fatalf("wrong button row for game %d: %#v", i, rows[i])
					}
				}
				if !slices.Equal(rows[count], []PinButton{{Text: "Мои игры", URL: pinTestURL}}) {
					t.Fatalf("wrong Mini App row: %#v", rows[count])
				}
			})
		}
	}
}

func TestPinRendererLiteralText(t *testing.T) {
	schedule := pinTestSchedule(1)
	game := &schedule.Games[0]
	game.Title = `Квиз <b>🎲</b> &lt;текст&gt;`
	game.Details = []string{"<i>Зал</i>\n& «улица»"}
	game.Main = []string{`Имя <a href="tg://user?id=7">♥️</a>`}
	game.Reserve = []string{"Оля & 🍿"}
	for _, format := range []PinFormat{PinText, PinRich} {
		t.Run(string(format), func(t *testing.T) {
			payload := mustRenderPin(t, schedule, format)
			for _, literal := range []string{game.Title, "<i>Зал</i> & «улица»", game.Main[0], game.Reserve[0]} {
				if !strings.Contains(payload.PreviewText, literal) {
					t.Fatalf("missing literal %q in %q", literal, payload.PreviewText)
				}
			}
			pinTestRows(t, payload, format)
			data, err := json.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
			var wire map[string]json.RawMessage
			if err := json.Unmarshal(data, &wire); err != nil {
				t.Fatal(err)
			}
			if format == PinText {
				if len(wire) != 3 || wire["text"] == nil || wire["parse_mode"] == nil || wire["reply_markup"] == nil ||
					!strings.Contains(payload.Text, "<b>Квиз &lt;b&gt;🎲&lt;/b&gt; &amp;lt;текст&amp;gt;</b>") {
					t.Fatalf("wrong escaped text JSON: %s", data)
				}
			} else if len(wire) != 1 || wire["rich_message"] == nil {
				t.Fatalf("wrong rich JSON: %s", data)
			}
		})
	}
}

func TestPinRendererWithoutBookingStatus(t *testing.T) {
	schedule := pinTestSchedule(1)
	schedule.Games[0].Status = ""
	for _, format := range []PinFormat{PinText, PinRich} {
		payload := mustRenderPin(t, schedule, format)
		pinTestRows(t, payload, format)
		if !strings.Contains(payload.PreviewText, "700 ₽/чел.\nСостав 2/2 · Аня, Витя\nРезерв · 1 · Саша") {
			t.Fatalf("%s: unexpected lineup or blank status line: %q", format, payload.PreviewText)
		}
	}
}

func TestPinRendererCompaction(t *testing.T) {
	for _, format := range []PinFormat{PinText, PinRich} {
		t.Run(string(format), func(t *testing.T) {
			schedule := pinTestSchedule(14)
			original := mustRenderPin(t, schedule, format)
			for i := range schedule.Games {
				schedule.Games[i].Details = []string{strings.Repeat("длинный адрес ", 400)}
			}
			withoutDetails := mustRenderPin(t, schedule, format)
			if !withoutDetails.Compact || strings.Contains(withoutDetails.PreviewText, "адрес") ||
				!strings.Contains(withoutDetails.PreviewText, "Аня, Витя\nРезерв · 1 · Саша") {
				t.Fatalf("expected details to be dropped first: %q", withoutDetails.PreviewText)
			}
			for i := range schedule.Games {
				schedule.Games[i].Main[0] = strings.Repeat("Длинное имя 🎲 ", 400)
			}
			withoutNames := mustRenderPin(t, schedule, format)
			if !withoutNames.Compact || strings.Contains(withoutNames.PreviewText, "Длинное имя") ||
				!strings.Contains(withoutNames.PreviewText, schedule.Games[0].Title) {
				t.Fatalf("expected names to be dropped before shortening titles: %q", withoutNames.PreviewText)
			}
			for i := range schedule.Games {
				schedule.Games[i].Title += " " + strings.Repeat("🎲", 3000)
			}
			shortened := mustRenderPin(t, schedule, format)
			if !shortened.Compact || !utf8.ValidString(shortened.PreviewText) ||
				strings.Count(shortened.PreviewText, "…") != 14 ||
				strings.Count(shortened.PreviewText, "Бронь подтверждена\nСостав 2/2\nРезерв · 1") != 14 {
				t.Fatalf("compact text lost required fields or has invalid Unicode: %q", shortened.PreviewText)
			}
			rows, fullRows := pinTestRows(t, shortened, format), pinTestRows(t, original, format)
			if len(rows) != len(fullRows) {
				t.Fatalf("compaction lost button rows: got %d, want %d", len(rows), len(fullRows))
			}
			for i, row := range rows {
				for j, button := range row {
					if button.CallbackData != fullRows[i][j].CallbackData || button.URL != fullRows[i][j].URL || !utf8.ValidString(button.Text) {
						t.Fatalf("button changed target or has invalid Unicode: %#v", button)
					}
				}
			}
		})
	}
}

func TestPinRendererLegacyTextEdit(t *testing.T) {
	for _, count := range []int{32, 47} {
		schedule := pinTestSchedule(count)
		for i := range schedule.Games {
			g := &schedule.Games[i]
			g.Title, g.Organizer = "Классика", "Квиз, плиз!"
			if count == 32 {
				g.Title += strings.Repeat("а", 56)
			}
			g.Main, g.Reserve, g.Capacity, g.AvailableSeats = nil, nil, 6, 6
			g.Status = "⏳ Ждём ответа по брони"
		}
		schedule.Games[0].Organizer = strings.Repeat("а", 100)
		schedule.Games[0].Status = ""
		before := mustRenderPin(t, schedule, PinText)
		schedule.Games[0].Main = []string{"Аня"}
		schedule.Games[0].AvailableSeats = 5
		after := mustRenderPin(t, schedule, PinText)
		rows := pinTestRows(t, after, PinText)
		if !after.Compact || len(rows) != count+1 || !reflect.DeepEqual(rows, pinTestRows(t, before, PinText)) ||
			strings.Count(after.PreviewText, "Классика") != count || !strings.Contains(after.PreviewText, "23.12 18:00") ||
			!strings.Contains(before.PreviewText, "0/6 · Резерв 0") || !strings.Contains(after.PreviewText, "23.12 18:00\n1/6 · Резерв 0") {
			t.Fatalf("lost game, seats or buttons on edit of %d games: %s", count, after.PreviewText)
		}
	}
}

func TestPinRendererLegacyNewYearEdit(t *testing.T) {
	schedule := pinTestSchedule(49)
	for i := range schedule.Games {
		g := &schedule.Games[i]
		g.Title = "Классика" + strings.Repeat("а", 16)
		g.StartsAt = schedule.PeriodStart.AddDate(0, 0, 9).Add(20*time.Hour + 30*time.Minute)
		g.Main, g.Reserve, g.Capacity, g.ReserveEnabled = nil, nil, 6, false
		g.AvailableSeats = 6
		g.Status = "✅ Бронь подтверждена"
	}
	before := mustRenderPin(t, schedule, PinText)
	schedule.Games[0].Main = []string{"Аня"}
	schedule.Games[0].AvailableSeats = 5
	after := mustRenderPin(t, schedule, PinText)
	rows := pinTestRows(t, after, PinText)
	if len(rows) != 50 || !reflect.DeepEqual(rows, pinTestRows(t, before, PinText)) ||
		strings.Count(after.PreviewText, "Классика") != 49 || strings.Count(after.PreviewText, "01.01.31 20:30") != 49 ||
		!strings.Contains(after.PreviewText, "1/6 · Без резерва") {
		t.Fatal("new year edit lost the date, roster or actions")
	}
}

func TestPinRendererTextLength(t *testing.T) {
	schedule := pinTestSchedule(1)
	game := &schedule.Games[0]
	game.Main, game.Reserve, game.Details = nil, nil, nil
	game.AvailableSeats = game.Capacity
	game.Status = "🎲"
	initial := mustRenderPin(t, schedule, PinText)
	game.Status += strings.Repeat("&", 4096-len(utf16.Encode([]rune(initial.PreviewText))))
	atLimit := mustRenderPin(t, schedule, PinText)
	if atLimit.Size != (PinSize{Format: PinText, Used: 4096, Limit: 4096}) {
		t.Fatal(atLimit.Size)
	}
	rich := mustRenderPin(t, schedule, PinRich)
	if rich.Size != (PinSize{Format: PinRich, Used: utf8.RuneCountInString(rich.PreviewText), Limit: 32768}) {
		t.Fatal(rich.Size)
	}
	if atLimit.Compact || len([]rune(atLimit.Text)) <= 4096 || len(utf16.Encode([]rune(atLimit.PreviewText))) != 4096 {
		t.Fatal("expected the limit to count UTF-16 units after entity parsing")
	}
	game.Status += strings.Repeat("&", 32)
	payload, err := Render(schedule, PinText)
	if !errors.Is(err, ErrPinOverflow) || !reflect.DeepEqual(payload, PinPayload{}) {
		t.Fatalf("expected overflow and no payload, got %#v, %v", payload, err)
	}
}

func TestPinRendererCallbackBytesAndActions(t *testing.T) {
	schedule := pinTestSchedule(3)
	schedule.Games[0].ID = strings.Repeat("я", 31)
	schedule.Games[0].Main = []string{"Аня"}
	schedule.Games[0].Reserve = nil
	schedule.Games[0].AvailableSeats = 1
	schedule.Games[1].StartsAt = schedule.Games[0].StartsAt
	schedule.Games[1].Status, schedule.Games[1].CanJoin = "В брони отказано", false
	schedule.Games[2].Status, schedule.Games[2].CanJoin, schedule.Games[2].CanLeave = "Игра идёт", false, false
	for _, format := range []PinFormat{PinText, PinRich} {
		t.Run(string(format), func(t *testing.T) {
			payload := mustRenderPin(t, schedule, format)
			rows := pinTestRows(t, payload, format)
			if len(rows) != 3 || len(rows[0]) != 1 || len(rows[1]) != 2 ||
				rows[0][0].CallbackData != "l:10000000000040008000000000000002" ||
				rows[1][0].CallbackData != "j:"+schedule.Games[0].ID || len(rows[1][0].CallbackData) != 64 {
				t.Fatalf("wrong actions or tied game order: %#v", rows)
			}
			if format == PinRich && rows[1][0].Text != "Записаться" {
				t.Fatalf("expected join while seats are available: %#v", rows[1])
			}
			if !strings.Contains(payload.PreviewText, "Игра идёт") {
				t.Fatal("game with closed registration was lost")
			}
		})
	}
	schedule.Games[0].ID += "b"
	if payload, err := Render(schedule, PinText); err == nil || !reflect.DeepEqual(payload, PinPayload{}) {
		t.Fatalf("accepted a 65-byte callback: %#v, %v", payload, err)
	}
}

func TestPinRendererHeldSeat(t *testing.T) {
	schedule := pinTestSchedule(1)
	schedule.Games[0].Main = []string{"Аня"}
	payload := mustRenderPin(t, schedule, PinRich)
	rows := pinTestRows(t, payload, PinRich)
	if rows[0][0].Text != "В резерв" || !strings.Contains(payload.PreviewText, "1/2 · Аня\nСвободных мест · 0") {
		t.Fatalf("held seat changed lineup or allowed direct join: %q, %v", payload.PreviewText, rows)
	}
}

func TestPinRendererCountLimits(t *testing.T) {
	for _, test := range []struct {
		format PinFormat
		games  int
	}{
		{PinText, 50},
		{PinRich, 249},
	} {
		t.Run(string(test.format), func(t *testing.T) {
			schedule := pinTestSchedule(test.games + 1)
			for i := range schedule.Games {
				game := &schedule.Games[i]
				game.StartsAt = schedule.PeriodStart.Add(time.Duration(i) * 30 * time.Minute)
				game.Main, game.Reserve, game.Details = nil, nil, nil
				game.AvailableSeats = game.Capacity
			}
			if test.format == PinText {
				schedule.Games[0].CanJoin = false // 99 game buttons plus "Мои игры".
			}
			games := schedule.Games
			schedule.Games = games[:test.games]
			if rows := pinTestRows(t, mustRenderPin(t, schedule, test.format), test.format); len(rows) != test.games+1 {
				t.Fatalf("at the limit expected a row per game and the app link, got %d rows", len(rows))
			}
			schedule.Games = games
			payload, err := Render(schedule, test.format)
			if !errors.Is(err, ErrPinOverflow) || !reflect.DeepEqual(payload, PinPayload{}) {
				t.Fatalf("expected overflow and no payload, got %#v, %v", payload, err)
			}
		})
	}
}
