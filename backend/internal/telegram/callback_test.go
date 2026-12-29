package telegram

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/LedLimon/quizzy/backend/internal/testutil"
)

func TestCallback(t *testing.T) {
	ctx := t.Context()
	pool, game := testutil.RegistrationGame(t)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	check := func(sql string) {
		t.Helper()
		var ok bool
		if err := pool.QueryRow(ctx, sql).Scan(&ok); err != nil || !ok {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	var answers []string
	var onCheck func()
	var failAnswer, limited bool
	var batch string
	status := "member"
	client := Client{BotID: 8, Membership: Membership{Token: "test", Transport: transport(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/bottest/getUpdates":
			return reply("[" + batch + "]")
		case "/bottest/getChatMember":
			if onCheck != nil {
				onCheck()
			}
			return reply(fmt.Sprintf(`{"user":{"id":%s,"first_name":"Первый контакт"},"status":%q}`,
				r.PostFormValue("user_id"), status))
		case "/bottest/answerCallbackQuery":
			if r.PostFormValue("chat_id") != "" || r.PostFormValue("callback_query_id") == "" {
				t.Fatal("expected a private callback answer")
			}
			answers = append(answers, r.PostFormValue("text"))
			if limited {
				return &http.Response{StatusCode: 429, Body: io.NopCloser(strings.NewReader(
					`{"ok":false,"error_code":429,"parameters":{"retry_after":60}}`))}, nil
			}
			if failAnswer {
				return nil, unavailable
			}
			return reply("true")
		default:
			t.Fatalf("unexpected Telegram request: %s", r.URL.Path)
			return nil, nil
		}
	})}}
	s := Updates{Pool: pool, Client: client}
	id := strings.ReplaceAll(game, "-", "")
	button := func(n, user int, data string) string {
		return fmt.Sprintf(`{"update_id":%d,"callback_query":{"id":"q%d","from":{"id":%d},"data":%q,
			"message":{"message_id":42,"date":123,"from":{"id":8,"is_bot":true},
			"chat":{"id":-1000000000001,"type":"supergroup"},"text":"В резерв"}}}`, n, n, user, data)
	}
	send := func(body string) {
		t.Helper()
		r := httptest.NewRequest("POST", "https://example.org/telegram/webhook", strings.NewReader(body))
		r.Header.Set("X-Telegram-Bot-Api-Secret-Token", "secret")
		w := httptest.NewRecorder()
		s.Webhook("secret")(w, r)
		if w.Code != 200 {
			t.Fatalf("webhook: %d", w.Code)
		}
	}
	press := func(body, want string) {
		t.Helper()
		before := len(answers)
		send(body)
		if worked, err := s.ProcessOne(ctx); err != nil || !worked {
			t.Fatalf("callback: worked=%v err=%v", worked, err)
		}
		if len(answers) != before+1 || !strings.Contains(answers[before], want) {
			t.Fatalf("want %q, got %v", want, answers[before:])
		}
	}

	join := button(1, 99, "j:"+id)
	press(join, "Ты в составе")
	press(button(2, 99, "j:"+id), "уже в составе")
	press(button(3, 99, "j:"+id), "уже в составе")
	press(join, answers[0])
	check(`SELECT count(*)=1 AND bool_and(status='MAIN' AND queue_seq=1) FROM registration`)
	check(`SELECT count(*)=1 FROM team_member m JOIN app_user u ON m.user_id=u.id
		WHERE u.telegram_user_id=99 AND NOT u.can_dm AND m.active AND m.role='PLAYER'`)
	press(strings.Replace(button(4, 5000000003, "j:"+id), "В резерв", "Записаться", 1), "резерве №1")
	press(button(5, 99, "l:"+id), "выписался")
	press(button(6, 99, "l:"+id), "Тебя нет")
	check(`SELECT count(*)=1 FROM registration WHERE status='MAIN' AND queue_seq=2 AND promoted_at IS NOT NULL`)
	check(`SELECT count(*)=1 FROM delivery_job WHERE kind='PROMOTED'`)
	for i, change := range [][2]string{
		{"-1000000000001", "-1000000000002"}, {`"message_id":42`, `"message_id":41`},
		{`"date":123`, `"date":0`}, {`"id":8`, `"id":9`}, {"supergroup", "channel"},
		{"j:" + id, "j:bad"}, {"j:" + id, ""}, {"j:" + id, strings.Repeat("x", 65)},
	} {
		press(strings.Replace(button(10+i, 99, "j:"+id), change[0], change[1], 1), "Кнопка больше не действует")
	}
	onCheck = func() {
		exec(`UPDATE delivery_job SET message_id=43 WHERE kind='REFRESH_PIN' AND status='SENT'`)
	}
	press(button(20, 99, "j:"+id), "Кнопка больше не действует")
	onCheck = nil
	exec(`UPDATE delivery_job SET message_id=42 WHERE kind='REFRESH_PIN' AND status='SENT'`)
	status = "unrecognized"
	press(button(21, 99, "j:"+id), "проверить участие")
	status = "left"
	press(button(22, 5000000008, "j:"+id), "Нет активного")
	status = "member"
	press(button(23, 5000000008, "j:"+id), "Нет активного")
	exec(`UPDATE game SET waitlist_enabled=false WHERE id=$1`, game)
	press(button(24, 99, "j:"+id), "Мест нет")
	exec(`UPDATE game SET waitlist_enabled=true WHERE id=$1`, game)
	var cancelled string
	if err := pool.QueryRow(ctx, `
		INSERT INTO game(team_id,title,starts_at,time_zone,details,min_to_book,capacity,waitlist_enabled,
			reminders,status,archived_at,roster_frozen_at,roster_snapshot)
		SELECT team_id,'Вторая игра',starts_at,time_zone,details,min_to_book,capacity,true,reminders,
			'CANCELLED',now(),now(),'{}' FROM game WHERE id=$1 RETURNING id`, game).Scan(&cancelled); err != nil {
		t.Fatal(err)
	}
	press(button(25, 99, "j:"+strings.ReplaceAll(cancelled, "-", "")), "отменена")
	onCheck = func() {
		exec(`UPDATE team_member SET active=false,version=version+1 WHERE user_id IN
			(SELECT id FROM app_user WHERE telegram_user_id=5000000007)`)
	}
	press(button(26, 5000000007, "j:"+id), "Нет активного")
	onCheck = nil
	exec(`ALTER TABLE delivery_job ADD CONSTRAINT refuse_pin CHECK (kind<>'REFRESH_PIN') NOT VALID`)
	press(button(27, 99, "j:"+id), "Не удалось изменить запись")
	exec(`ALTER TABLE delivery_job DROP CONSTRAINT refuse_pin`)
	check(`SELECT count(*)=2 FROM registration`)

	t.Run("expired lease cannot apply or answer", func(t *testing.T) {
		send(button(30, 99, "j:"+id))
		before := len(answers)
		onCheck = func() {
			exec(`UPDATE telegram_inbox SET lease_until=now() WHERE update_id=30`)
		}
		if ok, err := s.ProcessOne(ctx); !ok || err != nil || len(answers) != before {
			t.Fatalf("expired worker: %v %v", ok, err)
		}
		onCheck = nil
		check(`SELECT count(*)=2 FROM registration`)
		failAnswer = true
		if ok, err := s.ProcessOne(ctx); !ok || err == nil || len(answers) != before+1 || !strings.Contains(answers[before], "резерве №1") {
			t.Fatalf("expected a committed signup and a failed answer, got %v %v", ok, err)
		}
		check(`SELECT count(*)=3 FROM registration`)
		check(`SELECT status='PENDING' AND NOT payload ? 'UserID' AND NOT payload ? 'Data' FROM telegram_inbox WHERE update_id=30`)
		exec(`UPDATE telegram_inbox SET run_at=now()+interval '1 hour' WHERE update_id=30`)
		// Change the lineup before a fresh worker can deliver the pending answer.
		failAnswer = false
		press(button(31, 99, "l:"+id), "выписался")
		exec(`UPDATE telegram_inbox SET run_at=now() WHERE update_id=30`)
		onCheck = func() { t.Fatal("retried the mutation instead of the answer") }
		if ok, err := (Updates{Pool: pool, Client: client}).ProcessOne(ctx); !ok || err != nil ||
			len(answers) != before+3 || answers[before+2] != answers[before] {
			t.Fatalf("reply after restart: %v %v %v", ok, err, answers[before:])
		}
		onCheck = nil
		check(`SELECT count(*)=3 AND count(*) FILTER (WHERE status='WAITLIST')=0 FROM registration`)
	})
	t.Run("polling recovers a delayed leave after a new signup", func(t *testing.T) {
		batch = button(32, 99, "l:"+id)
		if next, err := s.pollOnce(ctx, 0); err != nil || next != 33 {
			t.Fatalf("poll update: %d %v", next, err)
		}
		exec(`UPDATE telegram_inbox SET run_at=now()+interval '1 hour' WHERE update_id=32`)
		press(button(33, 99, "j:"+id), "резерве №1")
		exec(`UPDATE telegram_inbox SET run_at=now() WHERE update_id=32`)
		if ok, err := s.ProcessOne(ctx); !ok || err != nil || !strings.Contains(answers[len(answers)-1], "изменилась") {
			t.Fatalf("stale leave: %v %v %v", ok, err, answers[len(answers)-1])
		}
		check(`SELECT count(*)=1 FROM registration WHERE status='WAITLIST'`)
	})
	t.Run("inaccessible message replay answers only the original callback", func(t *testing.T) {
		body := strings.Replace(button(35, 99, "j:"+id), `"date":123`, `"date":0`, 1)
		press(body, "Кнопка больше не действует")
		send(strings.Replace(body, "j:"+id, "l:"+id, 1))
		check(`SELECT status='DONE' FROM telegram_inbox WHERE update_id=35`)
		press(body, "Кнопка больше не действует")
		check(`SELECT count(*)=1 FROM registration WHERE status='WAITLIST'`)
	})
	t.Run("rate limited answer respects retry_after", func(t *testing.T) {
		limited = true
		send(button(36, 99, "j:"+id))
		if worked, err := s.ProcessOne(ctx); !worked || err == nil {
			t.Fatalf("expected rate limit, worked=%v err=%v", worked, err)
		}
		limited = false
		check(`SELECT status='PENDING' AND run_at >= now()+interval '55 seconds'
			AND payload ? 'Answer' AND NOT payload ? 'Data' FROM telegram_inbox WHERE update_id=36`)
		exec(`UPDATE telegram_inbox SET run_at=now() WHERE update_id=36`)
		if worked, err := s.ProcessOne(ctx); !worked || err != nil {
			t.Fatalf("retry: worked=%v err=%v", worked, err)
		}
	})
	t.Run("HTTP writer on another game can finish during callback", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		writer, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer writer.Rollback(t.Context())
		// The HTTP roster transaction holds this lock until it increments
		// the team revision. A callback must yield the team to that writer.
		if _, err := writer.Exec(ctx, `SELECT id FROM team_member WHERE team_id=$1 AND user_id=$2 FOR SHARE`,
			testutil.North, testutil.Dima); err != nil {
			t.Fatal(err)
		}
		send(button(37, 5000000003, "j:"+id))
		done := make(chan error, 1)
		go func() {
			_, err := s.ProcessOne(ctx)
			done <- err
		}()
		for {
			var waiting bool
			if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT FROM pg_stat_activity WHERE $1=ANY(pg_blocking_pids(pid)))`,
				writer.Conn().PgConn().PID()).Scan(&waiting); err != nil {
				t.Fatal(err)
			}
			if waiting {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if _, err := writer.Exec(ctx, `UPDATE team SET schedule_revision=schedule_revision+1 WHERE id=$1`, testutil.North); err != nil {
			t.Fatal(err)
		}
		if err := writer.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		check(`SELECT status='DONE' FROM telegram_inbox WHERE update_id=37`)
	})
	t.Run("deletion and replacement invalidate a delayed press", func(t *testing.T) {
		onCheck = func() {
			exec(`WITH replacement AS (
				INSERT INTO delivery_job(team_id,kind,dedupe_key,attempts)
				VALUES ($1,'REFRESH_PIN','replacement',1) RETURNING id
			)
			INSERT INTO delivery_attempt(job_id,attempt,chat_id,pin_observed_at)
			SELECT id,1,-1000000000001,clock_timestamp() FROM replacement`, testutil.North)
		}
		press(button(38, 5000000003, "l:"+id), "Кнопка больше не действует")
		onCheck = nil
		exec(`UPDATE delivery_attempt SET pin_message_id=43, pin_observed_at=clock_timestamp()
			WHERE job_id=(SELECT id FROM delivery_job WHERE dedupe_key='replacement')`)
		press(button(39, 5000000003, "l:"+id), "Кнопка больше не действует")
		check(`SELECT count(*)=1 FROM registration WHERE status='MAIN' AND queue_seq=2`)
		exec(`UPDATE delivery_job SET status='SENT', message_id=43, updated_at=clock_timestamp()
			WHERE dedupe_key='replacement'`)
		press(strings.Replace(button(41, 5000000003, "j:"+id), `"message_id":42`, `"message_id":43`, 1), "уже в составе")
	})
	t.Run("operator invalidated old pin", func(t *testing.T) {
		exec(`UPDATE delivery_attempt SET checked_at=clock_timestamp(), checked_chat_id=chat_id`)
		press(strings.Replace(button(40, 5000000003, "l:"+id), `"message_id":42`, `"message_id":43`, 1), "Кнопка больше не действует")
		check(`SELECT count(*)=1 FROM registration WHERE status='MAIN' AND queue_seq=2`)
	})
	check(`SELECT count(*)=0 FROM telegram_inbox WHERE status<>'DONE' OR payload IS NOT NULL`)
}
