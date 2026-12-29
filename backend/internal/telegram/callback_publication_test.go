package telegram

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/LedLimon/quizzy/backend/internal/testutil"
)

func TestCallbackLinkFallback(t *testing.T) {
	const app = "https://t.me/quiz_bot/quiz"
	calls := 0
	client := Client{Membership: Membership{Token: "test", Transport: transport(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.Path != "/bottest/answerCallbackQuery" || r.PostFormValue("callback_query_id") != "q" {
			t.Fatal("expected a private callback answer")
		}
		if calls == 1 {
			if r.PostFormValue("url") != app || r.PostFormValue("text") != staleButton {
				t.Fatal("missing reason or Mini App link")
			}
			return &http.Response{StatusCode: 400, Body: io.NopCloser(strings.NewReader(
				`{"ok":false,"error_code":400,"description":"Bad Request: URL_INVALID"}`))}, nil
		}
		if r.PostForm.Has("url") || r.PostFormValue("show_alert") != "true" || r.PostFormValue("text") != staleButton+"\n"+app {
			t.Fatal("expected a plain-text alert with the link")
		}
		return reply("true")
	})}}
	s := Updates{Client: client, MiniAppURL: app}
	if err := s.answerCallback(t.Context(), "q", s.refusal(staleButton)); err != nil || calls != 2 {
		t.Fatalf("fallback: calls=%d err=%v", calls, err)
	}
}

func TestCallbackPublication(t *testing.T) {
	ctx := t.Context()
	pool, legacy := testutil.RegistrationGame(t)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	scalar := func(sql string, args ...any) string {
		t.Helper()
		var value string
		if err := pool.QueryRow(ctx, sql, args...).Scan(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	// Keep the pre-publication post (42) in both chats. New posts have
	// independent addresses, even when Telegram reuses a number across chats.
	publish := func(team string, message int) string {
		t.Helper()
		return scalar(`
			WITH target AS (
				UPDATE team SET schedule_revision=schedule_revision+1 WHERE id=$1
				RETURNING id,chat_id,schedule_revision
			), post AS (
				INSERT INTO publication(team_id,chat_id,message_id,revision,rendered_revision,last_success_at,format)
				SELECT id,chat_id,$2,schedule_revision,schedule_revision,now(),'rich' FROM target
				RETURNING id,team_id,chat_id,message_id
			), sent AS (
				INSERT INTO delivery_job(team_id,publication_id,kind,dedupe_key,status,attempts,message_id,updated_at)
				SELECT team_id,id,'REFRESH_PIN','post:'||id,'SENT',1,message_id,clock_timestamp() FROM post
				RETURNING id
			), attempt AS (
				INSERT INTO delivery_attempt(job_id,attempt,chat_id) SELECT sent.id,1,chat_id FROM sent,post
			)
			SELECT id FROM post`, team, message)
	}
	game := func(post string) string {
		t.Helper()
		return scalar(`
			INSERT INTO game(team_id,publication_id,title,starts_at,time_zone,details,min_to_book,capacity,
				waitlist_enabled,reminders,status)
			SELECT p.team_id,p.id,g.title,g.starts_at,g.time_zone,g.details,1,1,true,g.reminders,'PUBLISHED'
			FROM publication p, game g WHERE p.id=$1 AND g.id=$2 RETURNING id`, post, legacy)
	}
	first := publish(testutil.North, 51)
	a, b := game(first), game(first)
	second := publish(testutil.North, 52)
	c := game(second)
	other := game(publish(testutil.Bridges, 51))

	const north, bridges = -1000000000001, -1000000000002
	const app = "https://t.me/quiz_bot/quiz"
	var batch string
	var answer url.Values
	var onLookup func()
	client := Client{BotID: 8, Membership: Membership{Token: "test", Transport: transport(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/bottest/getUpdates":
			return reply("[" + batch + "]")
		case "/bottest/getChatMember":
			if onLookup != nil {
				onLookup()
			}
			return reply(fmt.Sprintf(`{"user":{"id":%s,"first_name":"Игрок"},"status":"member"}`, r.PostFormValue("user_id")))
		case "/bottest/answerCallbackQuery":
			if err := r.ParseForm(); err != nil || answer != nil || r.PostForm.Has("chat_id") {
				t.Fatal("expected one private answer")
			}
			answer = r.PostForm
			return reply("true")
		default:
			t.Fatalf("unexpected Telegram request: %s", r.URL.Path)
			return nil, nil
		}
	})}}
	s := Updates{Pool: pool, Client: client, MiniAppURL: app}
	press := func(id, user, chat, message int, action, game, want, link string) {
		t.Helper()
		answer = nil
		batch = fmt.Sprintf(`{"update_id":%d,"callback_query":{"id":"q%d","from":{"id":%d},"data":"%s:%s",
			"message":{"message_id":%d,"date":123,"from":{"id":8,"is_bot":true},
			"chat":{"id":%d,"type":"supergroup"}}}}`, id, id, user, action, strings.ReplaceAll(game, "-", ""), message, chat)
		if _, err := s.pollOnce(ctx, 0); err != nil {
			t.Fatal(err)
		}
		if ok, err := s.ProcessOne(ctx); err != nil || !ok {
			t.Fatalf("callback %d: processed=%v err=%v", id, ok, err)
		}
		text := answer.Get("text")
		if answer.Get("callback_query_id") != fmt.Sprintf("q%d", id) || answer.Get("url") != link ||
			!strings.Contains(text, want) || (link != "" && text != want) {
			t.Errorf("callback %d: want %q and link %q, got %v", id, want, link, answer)
		}
	}

	press(1, 99, north, 51, "j", a, "Ты в составе", "")
	press(2, 99, north, 51, "j", a, "уже в составе", "")
	press(3, 99, north, 51, "j", a, "уже в составе", "")
	onLookup = func() { t.Fatal("duplicate update repeated the membership check") }
	press(1, 99, north, 51, "j", a, "Ты в составе", "")
	onLookup = nil
	if scalar(`SELECT count(*)::text FROM registration r JOIN team_member m ON m.id=r.member_id
		JOIN app_user u ON u.id=m.user_id WHERE r.game_id=$1 AND r.status='MAIN' AND r.queue_seq=1
			AND u.telegram_user_id=99 AND NOT u.can_dm AND m.active AND m.role='PLAYER'`, a) != "1" {
		t.Error("expected a single signup without Start")
	}
	press(4, 98, north, 51, "j", a, "резерве №1", "")
	press(5, 99, north, 51, "j", b, "Ты в составе", "")
	press(6, 99, north, 52, "j", c, "Ты в составе", "")
	press(7, 98, north, 52, "j", c, "резерве №1", "")
	press(8, 99, bridges, 51, "j", other, "Ты в составе", "")
	press(9, 98, bridges, 51, "j", other, "резерве №1", "")
	press(10, 99, north, 42, "j", legacy, "Ты в составе", "")

	lineups := func() string {
		return scalar("SELECT jsonb_agg(r ORDER BY r.id)::text FROM registration r")
	}
	before := lineups()
	const stale = "Кнопка больше не действует. Открой «Мои игры»"
	press(11, 99, north, 52, "l", a, stale, app)
	press(12, 97, north, 51, "j", c, stale, app)
	press(13, 99, bridges, 51, "l", a, stale, app)
	press(14, 99, north, 51, "l", other, stale, app)
	press(15, 99, north, 42, "l", b, stale, app)
	press(16, 99, north, 52, "l", legacy, stale, app)
	if scalar("SELECT count(*)::text FROM app_user WHERE telegram_user_id=97") != "0" {
		t.Fatal("wrong publication established a new membership")
	}
	exec(`INSERT INTO delivery_job(team_id,publication_id,kind,dedupe_key,status,last_error)
		VALUES ($1,$2,'REFRESH_PIN','uncertain','UNKNOWN','timeout')`, testutil.North, second)
	press(17, 99, north, 52, "l", c, stale, app)
	press(18, 98, north, 51, "j", a, "резерве", "")
	exec("UPDATE delivery_job SET status='SUPERSEDED' WHERE dedupe_key='uncertain'")
	onLookup = func() {
		exec("UPDATE publication SET message_id=NULL,rendered_revision=NULL WHERE id=$1", second)
	}
	press(19, 99, north, 52, "l", c, stale, app)
	onLookup = nil
	exec("UPDATE publication SET message_id=53 WHERE id=$1", second)
	press(20, 99, north, 53, "l", c, stale, app)
	exec("UPDATE publication SET rendered_revision=revision,last_success_at=now() WHERE id=$1", second)
	// Redelivery of the rejected update must not remove the player now.
	press(20, 99, north, 53, "l", c, stale, app)
	press(21, 99, north, 52, "l", c, stale, app)
	press(22, 99, north, 53, "j", c, "уже в составе", "")
	exec(`UPDATE game SET status='CANCELLED',archived_at=now(),roster_frozen_at=now(),roster_snapshot='{}'
		WHERE id=$1`, a)
	press(23, 99, north, 51, "l", a, "Игра отменена", app)
	press(24, 99, north, 52, "j", a, stale, app)
	press(25, 99, north, 51, "j", b, "уже в составе", "")
	// A migrated delivery can have a confirmed address but no revision.
	exec("UPDATE publication SET format=NULL,rendered_revision=NULL WHERE id=$1", first)
	press(26, 99, north, 51, "j", b, "уже в составе", "")
	exec(`UPDATE delivery_attempt SET checked_chat_id=chat_id,checked_at=clock_timestamp()
		WHERE job_id=(SELECT id FROM delivery_job WHERE publication_id=$1 AND status='SENT')`, first)
	press(27, 99, north, 51, "l", b, stale, app)
	if lineups() != before {
		t.Fatal("rejected or repeated callback changed a lineup or queue")
	}
	press(28, 99, north, 53, "l", c, "выписался", "")
}
