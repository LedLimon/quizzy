package telegram

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LedLimon/quizzy/backend/internal/storage"
	"github.com/LedLimon/quizzy/backend/internal/teams"
	"github.com/LedLimon/quizzy/backend/internal/testutil"
)

func TestWelcome(t *testing.T) {
	ctx := t.Context()
	pool, err := storage.Open(ctx, testutil.Postgres(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := storage.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	for i := int64(1); i <= 6; i++ {
		testutil.SetupInviter(t, pool, i)
	}
	const app = "https://t.me/quiz_bot/quiz"
	const admin = `"status":"administrator","can_pin_messages":false`
	const regular = `"status":"member"`
	const muted = `"status":"administrator","can_send_messages":false`
	const removed = `"status":"kicked"`
	var mu sync.Mutex
	buttons := map[string][]string{}
	answers := map[string][]string{}
	edits := map[string][]string{}
	sends := map[string][]string{}
	bot := admin
	var onActor func()
	var lookups int
	actorRole := "administrator"
	var editError, welcomeError string
	reject := func(code int, description string) (*http.Response, error) {
		body := fmt.Sprintf(`{"ok":false,"error_code":%d,"description":%q,"parameters":{"retry_after":45}}`, code, description)
		return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body))}, nil
	}
	client := Client{BotID: 42, Membership: Membership{Token: "test",
		Transport: transport(func(r *http.Request) (*http.Response, error) {
			chatID, text := r.PostFormValue("chat_id"), r.PostFormValue("text")
			if r.URL.Path == "/bottest/getChatMember" && r.PostFormValue("user_id") != "42" && onActor != nil {
				onActor()
			}
			mu.Lock()
			defer mu.Unlock()
			switch r.URL.Path {
			case "/bottest/getChat":
				lookups++
				return reply(fmt.Sprintf(`{"id":%s,"type":"supergroup","title":"Группа %s","permissions":{"can_send_messages":true}}`, chatID, chatID))
			case "/bottest/getChatMember":
				id := r.PostFormValue("user_id")
				if id == "42" {
					return reply(`{"user":{"id":42,"is_bot":true},` + bot + `}`)
				}
				status := actorRole
				return reply(fmt.Sprintf(`{"user":{"id":%s,"first_name":"Тест"},"status":%q}`, id, status))
			case "/bottest/answerCallbackQuery":
				id := r.PostFormValue("callback_query_id")
				if id == "" || chatID != "" || r.PostFormValue("url") != "" || text == "" {
					t.Errorf("expected a personal answer, got %v", r.PostForm)
				}
				answers[id] = append(answers[id], text)
				return reply("true")
			case "/bottest/sendMessage":
				if !strings.Contains(text, "Подключим") {
					if !strings.Contains(r.PostFormValue("reply_markup"), "Открыть Quizzy") || r.PostFormValue("message_id") != "" {
						t.Errorf("unexpected keyboard or target in %v", r.PostForm)
					}
					sends[chatID] = append(sends[chatID], r.PostFormValue("reply_markup"))
					return reply(`{"message_id":99}`)
				}
				var k PinKeyboard
				if json.Unmarshal([]byte(r.PostFormValue("reply_markup")), &k) != nil ||
					len(k.Rows) != 1 || len(k.Rows[0]) != 1 || k.Rows[0][0].Text != "Подключить команду" ||
					k.Rows[0][0].URL != "" || len(k.Rows[0][0].CallbackData) > 64 {
					t.Errorf("unexpected welcome keyboard: %v", r.PostForm)
					return nil, unavailable
				}
				buttons[chatID] = append(buttons[chatID], k.Rows[0][0].CallbackData)
				switch welcomeError {
				case "timeout":
					return nil, unavailable
				case "limited":
					return reject(429, "Too Many Requests")
				}
				return reply(fmt.Sprintf(`{"message_id":%d}`, 70+len(buttons[chatID])))
			case "/bottest/editMessageText":
				msgID := r.PostFormValue("message_id")
				if !strings.Contains(r.PostFormValue("reply_markup"), "Открыть Quizzy") || strings.Contains(r.PostFormValue("reply_markup"), "callback_data") {
					t.Errorf("edit did not remove the button: %v", r.PostForm)
				}
				edits[chatID] = append(edits[chatID], msgID+" "+r.PostFormValue("reply_markup"))
				if editError == "timeout" {
					return nil, unavailable
				}
				if editError != "" {
					return reject(400, editError)
				}
				return reply(`{"message_id":` + msgID + `}`)
			default:
				t.Errorf("unexpected Bot API call %s", r.URL.Path)
				return nil, unavailable
			}
		})}}
	// No worker state survives between deliveries.
	worker := func() Updates {
		return Updates{Pool: pool, Client: client, MiniAppURL: app, Teams: teams.Connector{
			Pool: pool, Telegram: client, ImportBotID: client.BotID, Now: func() time.Time { return time.Unix(100, 0) },
		}}
	}
	check := func(sql string, args ...any) {
		t.Helper()
		var ok bool
		if err := pool.QueryRow(ctx, sql, args...).Scan(&ok); err != nil || !ok {
			t.Fatalf("%s %v: %v", sql, args, err)
		}
	}
	exec := func(sql string) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	save := func(body string) {
		t.Helper()
		var u update
		if err := json.Unmarshal([]byte(body), &u); err != nil {
			t.Fatal(err)
		}
		if err := worker().save(ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	step := func(want bool) {
		t.Helper()
		if worked, err := worker().ProcessOne(ctx); err != nil || worked != want {
			t.Fatalf("worked=%v err=%v, want %v", worked, err, want)
		}
	}
	change := func(id, chatID, date int, kind, status string) string {
		old := "member"
		switch id {
		case 4, 6, 17, 21, 22, 27, 30, 32, 35, 40:
			old = "left"
		}
		return fmt.Sprintf(`{"update_id":%d,"my_chat_member":{"chat":{"id":%d,"type":%q},"date":%d,
			"from":{"id":%d},"old_chat_member":{"user":{"id":42,"is_bot":true},"status":%q},
			"new_chat_member":{"user":{"id":42,"is_bot":true},%s}}}`, id, chatID, kind, date, -chatID, old, status)
	}
	press := func(id, chatID, msgID, actor int, data string) string {
		return fmt.Sprintf(`{"update_id":%d,"callback_query":{"id":"q%d","data":%q,"from":{"id":%d},
			"message":{"message_id":%d,"date":100,"from":{"id":42,"is_bot":true},"chat":{"id":%d,"type":"private"}}}}`,
			id, id, data, actor, msgID, -chatID)
	}
	process := func(body string) { t.Helper(); save(body); step(true) }
	expect := func(id int, want string) {
		t.Helper()
		got := answers[fmt.Sprintf("q%d", id)]
		if len(got) != 1 || !strings.Contains(got[0], want) {
			t.Fatalf("answer %d: %q, want %q", id, got, want)
		}
	}
	connected := func(chatID string) string {
		t.Helper()
		var key string
		if err := pool.QueryRow(ctx, `SELECT public_key FROM team WHERE chat_id::text=$1 AND name='Группа '||$1
			AND city='Санкт-Петербург' AND time_zone='Europe/Moscow' AND schedule_revision=0`, chatID).Scan(&key); err != nil {
			t.Fatal(err)
		}
		return `{"inline_keyboard":[[{"text":"Открыть Quizzy","url":"` + app + "?startapp=" + key + `"}]]}`
	}

	for _, ignored := range []string{change(1, 1, 100, "private", admin), change(2, -1, 100, "channel", admin)} {
		save(ignored)
		step(false)
	}
	first := change(4, -1, 99, "group", regular)
	process(first)
	save(first)
	step(false)
	process(change(5, -1, 100, "group", admin))
	process(change(6, -2, 99, "supergroup", muted))
	if len(buttons["2"]) != 1 {
		t.Fatal("missing private invitation while muted")
	}
	process(change(7, -2, 100, "supergroup", admin))
	process(change(8, -2, 100, "supergroup", admin))
	if len(buttons) != 2 || len(buttons["1"]) != 1 || len(buttons["2"]) != 1 {
		t.Fatalf("welcomes: %v", buttons)
	}
	a, b := buttons["1"][0], buttons["2"][0]
	before := lookups
	process(press(9, -1, 71, 1, b))
	process(press(10, -1, 72, 1, a))
	expect(9, staleWelcome)
	expect(10, staleWelcome)
	if lookups != before {
		t.Fatal("foreign button reached Telegram checks")
	}
	process(press(11, -3, 71, 3, a))
	expect(11, staleWelcome)
	actorRole = "member"
	process(press(111, -1, 71, 1, a))
	expect(111, "владелец или администратор")
	actorRole = "administrator"
	bot = regular
	process(press(12, -1, 71, 1, a))
	expect(12, "администратором")
	bot = muted
	process(press(13, -1, 71, 1, a))
	expect(13, "отправлять сообщения")
	check("SELECT NOT EXISTS(SELECT FROM team) AND NOT EXISTS(SELECT FROM team_member)")
	if len(edits)+len(sends) != 0 {
		t.Fatal("personal refusal was sent to the group")
	}

	// Both workers must pass the live checks before either can grant access.
	bot = admin
	race := func(left, right string) {
		t.Helper()
		save(left)
		save(right)
		arrived, release := make(chan struct{}, 2), make(chan struct{})
		onActor = func() { arrived <- struct{}{}; <-release }
		wait := make(chan error, 2)
		for range 2 {
			go func() { _, err := worker().ProcessOne(ctx); wait <- err }()
		}
		for range 2 {
			select {
			case <-arrived:
			case <-time.After(5 * time.Second):
				close(release)
				t.Fatal("both first setups did not reach the live checks")
			}
		}
		close(release)
		for range 2 {
			if err := <-wait; err != nil {
				t.Fatal(err)
			}
		}
		onActor = nil
		step(false)
	}
	race(press(14, -1, 71, 1, a), press(15, -1, 71, 1, a))
	winner := 14
	if len(answers["q15"]) == 1 && answers["q15"][0] == setupHints["CONNECTED"] {
		winner = 15
	}
	expect(winner, setupHints["CONNECTED"])
	expect(29-winner, staleWelcome)
	check(`SELECT count(*)=1 AND bool_and(i.bot_id=42 AND i.chat_id=-1 AND t.chat_id=i.chat_id)
		FROM telegram_participant_import i JOIN team t ON t.id=i.team_id`)
	process(press(winner, -1, 71, 1, a))
	if got := answers[fmt.Sprintf("q%d", winner)]; len(got) != 2 || got[0] != got[1] {
		t.Fatalf("duplicate callback: %q", got)
	}
	if got := edits["1"]; len(got) != 1 || got[0] != "71 "+connected("-1") || len(sends) != 0 {
		t.Fatalf("first confirmation: edits=%v sends=%v", edits, sends)
	}
	check(`SELECT count(*)=1 AND bool_and(u.telegram_user_id=$1 AND m.role='ADMIN' AND m.active)
		FROM team_member m JOIN app_user u ON u.id=m.user_id`, 1)
	process(change(16, -1, 101, "group", removed))
	process(change(17, -1, 102, "group", admin))
	if len(buttons["1"]) != 1 {
		t.Fatal("greeted a connected team")
	}

	// A stale removal cannot retire a newer invitation. A queued real
	// removal must invalidate it even though callbacks run first.
	process(change(18, -2, 99, "supergroup", removed))
	save(change(19, -2, 101, "supergroup", removed))
	process(press(20, -2, 71, 2, b))
	expect(20, staleWelcome)
	step(true)
	process(change(21, -2, 100, "supergroup", admin))
	if len(buttons["2"]) != 1 {
		t.Fatal("stale event revived a removed bot")
	}
	process(change(22, -2, 102, "supergroup", admin))
	if len(buttons["2"]) != 2 {
		t.Fatal("missing replacement welcome")
	}
	process(press(23, -2, 71, 2, b))
	expect(23, staleWelcome)
	editError = "Bad Request: message to edit not found"
	second := press(24, -2, 72, 2, buttons["2"][1])
	process(second)
	process(second)
	if got := sends["2"]; len(got) != 1 || got[0] != connected("-2") || len(edits["2"]) != 1 || edits["2"][0] != "72 "+got[0] {
		t.Fatalf("fallback: edits=%v sends=%v", edits, sends)
	}
	check(`SELECT count(DISTINCT public_key)=2 FROM team`)
	check(`SELECT count(*)=2 AND bool_and(active AND role='ADMIN') FROM team_member`)
	exec(`UPDATE team SET name='Своя команда' WHERE chat_id=-2;
		UPDATE team_member SET role='PLAYER',active=false WHERE team_id=(SELECT id FROM team WHERE chat_id=-2)`)
	process(press(25, -2, 72, 2, buttons["2"][1]))
	expect(25, staleWelcome)
	check(`SELECT name='Своя команда' AND NOT EXISTS(SELECT FROM team_member m WHERE m.team_id=t.id AND active)
		FROM team t WHERE chat_id=-2`)
	editError = ""
	process(`{"update_id":26,"message":{"chat":{"id":-2,"type":"supergroup"},"from":{"id":1},"text":"/setup"}}`)
	check(`SELECT count(*)=1 FROM audit_log WHERE action='ADMIN_RECOVERED'`)

	process(change(27, -3, 100, "group", admin))
	race(press(28, -3, 71, 3, buttons["3"][0]), `{"update_id":29,"message":{"chat":{"id":-3,"type":"group"},"from":{"id":3},"text":"/setup"}}`)
	check(`SELECT count(*)=1 FROM team_member m JOIN team t ON t.id=m.team_id WHERE t.chat_id=-3 AND active AND role='ADMIN'`)
	if len(edits["3"]) != 1 || edits["3"][0] != "71 "+connected("-3") || len(answers["q28"]) != 1 || len(sends["3"]) != 0 {
		t.Fatalf("manual setup race: edits=%v sends=%v answers=%v", edits["3"], sends["3"], answers["q28"])
	}
	check(`SELECT NOT EXISTS(SELECT FROM delivery_job) AND NOT EXISTS(SELECT FROM publication)`)

	welcomeError = "timeout"
	process(change(30, -4, 100, "group", admin))
	process(change(31, -4, 101, "group", admin))
	if len(buttons["4"]) != 1 {
		t.Fatal("retried an uncertain send")
	}
	welcomeError = "limited"
	process(change(32, -5, 100, "group", admin))
	process(change(33, -5, 101, "group", admin))
	welcomeError = ""
	exec("UPDATE telegram_setup_hint SET run_at=now() WHERE chat_id=-5")
	step(true)
	if got := buttons["5"]; len(got) != 2 || got[0] != got[1] {
		t.Fatal("rate limit changed the invitation")
	}
	editError = "timeout"
	process(press(34, -5, 72, 5, buttons["5"][1]))
	exec("UPDATE telegram_setup_hint SET updated_at=now()-interval '2 minutes' WHERE update_id=34")
	editError = "Bad Request: message is not modified"
	step(true)
	step(false)
	check(`SELECT status='SENT' AND message_id=72 FROM telegram_setup_hint WHERE update_id=34`)
	if len(sends["5"]) != 0 || len(edits["5"]) != 2 {
		t.Fatal("uncertain edit created a duplicate confirmation")
	}

	// The bot can lose rights after getChatMember checks it, while we
	// are still checking the person. A fresh click must repeat both checks.
	editError = ""
	process(change(35, -6, 100, "group", admin))
	last := buttons["6"][0]
	onActor = func() { process(change(37, -6, 100, "group", muted)) }
	process(press(36, -6, 71, 6, last))
	onActor = nil
	expect(36, botSetupHelp)
	check("SELECT NOT EXISTS(SELECT FROM team WHERE chat_id=-6)")
	// A promotion is already visible via the API, but the corresponding
	// update has not arrived yet. This is still the same second.
	process(press(38, -6, 71, 6, last))
	expect(38, setupHints["CONNECTED"])
	if len(buttons["6"]) != 1 || len(edits["6"]) != 1 || edits["6"][0] != "71 "+connected("-6") {
		t.Fatal("did not reuse the welcome after a permission change")
	}

	// With two workers the new join can finish before the preceding
	// removal. The explicit left -> administrator transition is sufficient
	// to retire the previous invitation, even when its send was uncertain.
	rejoin := change(40, -4, 103, "group", admin)
	process(rejoin)
	process(change(39, -4, 102, "group", removed))
	save(rejoin)
	step(false)
	if len(buttons["4"]) != 2 || buttons["4"][0] == buttons["4"][1] {
		t.Fatal("late removal hid the new membership")
	}
	process(press(41, -4, 72, 4, buttons["4"][1]))
	expect(41, setupHints["CONNECTED"])
}
