package recovery_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"

	"github.com/LedLimon/quizzy/backend/internal/delivery"
	"github.com/LedLimon/quizzy/backend/internal/games"
	"github.com/LedLimon/quizzy/backend/internal/identity"
	"github.com/LedLimon/quizzy/backend/internal/roster"
	"github.com/LedLimon/quizzy/backend/internal/storage"
	"github.com/LedLimon/quizzy/backend/internal/teams"
	"github.com/LedLimon/quizzy/backend/internal/telegram"
	"github.com/LedLimon/quizzy/backend/internal/testutil"
)

const (
	north   = testutil.North
	bridges = testutil.Bridges
	chatA   = -1000000000001
	chatB   = -1000000000002
	moved   = -1000000000003
	dima    = testutil.DimaTelegram
	julia   = 5000000007
	peter   = 5000000008
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// Each test owns its source and restore target. Neither path accepts a DSN.
func database(t *testing.T, opts ...testcontainers.ContainerCustomizer) *postgres.PostgresContainer {
	t.Helper()
	db, err := postgres.Run(t.Context(), "postgres:16.14-alpine", append(opts,
		postgres.WithDatabase("quizzy"), postgres.WithPassword(uuid.NewString()),
		testcontainers.WithEnv(map[string]string{"EXTERNAL_DELIVERY_ENABLED": "false"}),
		postgres.BasicWaitStrategies())...)
	testcontainers.CleanupContainer(t, db)
	check(t, err)
	return db
}

// The official image runs init scripts on a socket-only server before
// accepting TCP connections. quarantine.sql checks this and the restore role.
func restore(t *testing.T, source *postgres.PostgresContainer) *postgres.PostgresContainer {
	t.Helper()
	ctx := t.Context()
	code, _, err := source.Exec(ctx, []string{"pg_dump", "-w", "-Fc", "--no-owner", "--no-acl", "-U", "postgres", "-d", "quizzy", "-f", "/tmp/quizzy.dump"})
	check(t, err)
	if code != 0 {
		t.Fatalf("pg_dump exit %d", code)
	}
	dump, err := source.CopyFileFromContainer(ctx, "/tmp/quizzy.dump")
	check(t, err)
	defer dump.Close()
	const init = `#!/bin/sh
set -eu
createuser -U postgres --no-superuser --no-createdb --no-createrole quizzy
psql -X -U postgres -d quizzy -v ON_ERROR_STOP=1 -c 'ALTER DATABASE quizzy OWNER TO quizzy'
pg_restore -U quizzy -d quizzy --single-transaction --exit-on-error --no-acl --no-owner /tmp/quizzy.dump
test "$EXTERNAL_DELIVERY_ENABLED" = false
psql -X -U quizzy -d quizzy -v ON_ERROR_STOP=1 -f /tmp/quarantine.sql -f /tmp/quarantine.sql
`
	return database(t, testcontainers.WithFiles(
		testcontainers.ContainerFile{Reader: dump, ContainerFilePath: "/tmp/quizzy.dump", FileMode: 0644},
		testcontainers.ContainerFile{HostFilePath: "../../../infra/quarantine.sql", ContainerFilePath: "/tmp/quarantine.sql", FileMode: 0644},
		testcontainers.ContainerFile{Reader: strings.NewReader(init), ContainerFilePath: "/docker-entrypoint-initdb.d/restore.sh", FileMode: 0755},
	))
}

type fixture struct {
	*testing.T
	games.Service
	now           time.Time
	bot           *botAPI
	inbox         telegram.Updates
	pins, notices delivery.Worker
}

func boot(t *testing.T, db *postgres.PostgresContainer, bot *botAPI, at time.Time) *fixture {
	t.Helper()
	ctx := t.Context()
	dsn, err := db.ConnectionString(ctx, "sslmode=disable")
	check(t, err)
	pool, err := storage.Open(ctx, dsn)
	check(t, err)
	t.Cleanup(pool.Close)
	f := &fixture{T: t, now: at, bot: bot}
	now := func() time.Time { return f.now }
	client := telegram.Client{BotID: 42, Membership: telegram.Membership{
		Token: testutil.BotToken, Transport: bot,
	}}
	f.Service = games.Service{
		Pool: pool, Access: teams.Access{Pool: pool, Members: client, Now: now},
		MiniAppURL: "https://t.me/quiz_bot/demo", PinFormat: telegram.PinRich,
	}
	f.inbox = telegram.Updates{
		Pool: pool, Client: client, MiniAppURL: f.MiniAppURL,
		Teams: teams.Connector{Pool: pool, Telegram: client, Now: now, DefaultTimeZone: time.UTC},
	}
	sync := telegram.PinSync{Client: client, Render: f.RenderPin}
	f.pins = delivery.Worker{Pool: pool, Kind: "REFRESH_PIN", Prepare: sync.Prepare}
	f.notices = (delivery.NotificationSender{
		Now: now, MiniAppURL: f.MiniAppURL, Send: client.SendNotification, Offer: client.DeliverOffer,
	}).Worker(pool)
	return f
}

func source(t *testing.T) (*fixture, *postgres.PostgresContainer) {
	t.Helper()
	db := database(t)
	f := boot(t, db, &botAPI{t: t, posts: map[address]*post{}}, time.Now().UTC().Truncate(time.Second))
	check(t, storage.Migrate(t.Context(), f.Pool))
	testutil.TwoTeams(t, f.Pool)
	return f, db
}

func (f *fixture) require(query string, args ...any) {
	f.Helper()
	var ok bool
	check(f.T, f.Pool.QueryRow(f.Context(), query, args...).Scan(&ok))
	if !ok {
		f.Fatalf("invariant failed: %s", query)
	}
}

func (f *fixture) login(id int64) identity.Actor {
	f.Helper()
	sessions := identity.Sessions{Pool: f.Pool, Teams: f.Access, Now: f.Access.Now, BotToken: testutil.BotToken}
	launch := testutil.SignedLaunch(fmt.Sprintf(`{"id":%d,"first_name":"Test"}`, id), "", f.now)
	s, err := sessions.Login(f.Context(), launch, uuid.NewString(), "/api/v1/auth/telegram")
	check(f.T, err)
	actor, err := sessions.Authenticate(f.Context(), s.Token)
	check(f.T, err)
	return actor
}

func command(body string) games.Command {
	return games.Command{Key: uuid.NewString(), Target: "/games", Body: []byte(body)}
}

func (f *fixture) publish(team string, actor identity.Actor, capacity int) string {
	f.Helper()
	_, ids := f.publishBatch(team, actor, capacity, "Кино")
	return ids[0]
}

func (f *fixture) publishBatch(team string, actor identity.Actor, capacity int, titles ...string) (string, []string) {
	f.Helper()
	ctx := f.Context()
	var ids, drafts []string
	for i, title := range titles {
		draft, err := f.CreateDraft(ctx, team, actor, command(fmt.Sprintf(`{"fields":{"title":%[3]q,"startsAt":%[1]q,
        "format":"OFFLINE","venue":"Кафе","address":"Улица, 1","capacity":%[2]d,"minToBook":%[2]d,
        "reminders":{"dayBefore":true,"twoHoursBefore":true,"localTime":null}},"joinCreator":false}`,
			f.now.Add(time.Duration(48+i)*time.Hour).Format(time.RFC3339), capacity, title)))
		check(f.T, err)
		ids = append(ids, draft.Game.ID)
		drafts = append(drafts, fmt.Sprintf(`{"gameId":%q,"expectedVersion":1}`, draft.Game.ID))
	}
	batch := `"drafts":[` + strings.Join(drafts, ",") + `]`
	preview, err := f.Preview(ctx, team, actor, command("{"+batch+"}"))
	check(f.T, err)
	cmd := command(fmt.Sprintf(`{%s,"expectedPreviewVersion":%q}`, batch, preview.PreviewVersion))
	pub, err := f.Publish(ctx, team, actor, cmd)
	check(f.T, err)
	replay, err := f.Publish(ctx, team, actor, cmd)
	check(f.T, err)
	if replay.ID != pub.ID {
		f.Fatal("duplicate publication on replay")
	}
	return pub.ID, ids
}

func (f *fixture) drain(w delivery.Worker) {
	f.Helper()
	for range 30 {
		worked, err := w.RunOnce(f.Context())
		check(f.T, err)
		if !worked {
			return
		}
	}
	f.Fatal("delivery queue did not become idle")
}

func (f *fixture) tick() {
	f.Helper()
	check(f.T, f.ProcessLifecycle(f.Context()))
	check(f.T, f.ProcessBookingChecks(f.Context()))
	check(f.T, f.pins.Refresh(f.Context(), ""))
	f.drain(f.pins)
	f.drain(f.notices)
}

func (f *fixture) pin(team, status string) delivery.Pin {
	f.Helper()
	var pin delivery.Pin
	check(f.T, pgx.BeginFunc(f.Context(), f.Pool, func(tx pgx.Tx) error {
		var err error
		pin, _, err = delivery.ReadPin(f.Context(), tx, team)
		return err
	}))
	if pin.Status != status {
		f.Fatalf("want pin %s, got %s", status, pin.Status)
	}
	return pin
}

// Compare the actual HTTP payload, including buttons and links, with a
// fresh render. A matching revision alone is not proof of delivery.
func (f *fixture) current(team string, chat int64) *post {
	f.Helper()
	pin := f.pin(team, "DELIVERED")
	if !pin.CanPin || pin.RenderedRevision == nil || *pin.RenderedRevision != pin.ScheduleRevision {
		f.Fatal("pin revision or rights out of date")
	}
	var publicationID string
	check(f.T, f.Pool.QueryRow(f.Context(), "SELECT id FROM publication WHERE team_id=$1", team).Scan(&publicationID))
	return f.delivered(team, chat, publicationID)
}

func (f *fixture) delivered(team string, chat int64, publicationID string) *post {
	f.Helper()
	var id int
	check(f.T, f.Pool.QueryRow(f.Context(), `SELECT message_id FROM publication_delivery
		WHERE team_id=$1 AND id=$2 AND chat_id=$3 AND status='DELIVERED'
			AND rendered_revision=revision AND can_send`, team, publicationID, chat).Scan(&id))
	want, err := f.RenderPin(f.Context(), team, &publicationID)
	check(f.T, err)
	payload, err := json.Marshal(want.RichMessage)
	check(f.T, err)
	got := f.bot.posts[address{chat, id}]
	if got == nil || got.payload != string(payload) {
		f.Fatal("expected current schedule in this chat")
	}
	return got
}

func (f *fixture) found(actor identity.Actor, p delivery.Pin, id int) error {
	f.Helper()
	if p.Review == nil {
		f.Fatal("missing review")
	}
	_, err := f.RepairPin(f.Context(), north, actor, command(fmt.Sprintf(
		`{"decision":"FOUND","jobId":%q,"attempt":%d,"messageId":%d}`, p.Review.JobID, p.Review.Attempt, id)))
	return err
}

// In-memory HTTP transport. Requests never fall through to a network client.
// The posts outlive each backend instance, including a lost send response.
type address struct {
	chat int64
	id   int
}

type post struct {
	id      int
	payload string
	edits   int
}

type botAPI struct {
	t                *testing.T
	posts            map[address]*post
	sends, edits     int
	answers, notices []string
	invitations      map[int]string
	interrupt        context.CancelFunc
	loseSend         bool
}

func (b *botAPI) RoundTrip(req *http.Request) (*http.Response, error) {
	defer req.Body.Close()
	chat, _ := strconv.ParseInt(req.PostFormValue("chat_id"), 10, 64)
	id, _ := strconv.Atoi(req.PostFormValue("message_id"))
	method := path.Base(req.URL.Path)
	var result string
	switch method {
	case "getChatMember":
		user := req.PostFormValue("user_id")
		if user == "42" {
			result = `{"user":{"id":42,"is_bot":true},"status":"administrator","can_pin_messages":false}`
		} else {
			role := "member"
			if user == "5000000008" {
				role = "administrator"
			}
			result = fmt.Sprintf(`{"user":{"id":%s,"first_name":"Test"},"status":%q}`, user, role)
		}
	case "getChat":
		result = fmt.Sprintf(`{"id":%d,"type":"group","title":"Test"}`, chat)
	case "answerCallbackQuery":
		if b.interrupt != nil {
			b.interrupt()
			b.interrupt = nil
			return nil, context.Canceled
		}
		b.answers = append(b.answers, req.PostFormValue("text"))
		result = "true"
	case "sendMessage":
		if chat != chatA && (chat != peter || !strings.Contains(req.PostFormValue("reply_markup"), "Открыть Quizzy")) {
			b.t.Fatal("notice routed to wrong chat")
		}
		b.notices = append(b.notices, req.PostFormValue("text")+req.PostFormValue("reply_markup"))
		id = 500 + len(b.notices)
		if keyboard := req.PostFormValue("reply_markup"); keyboard != "" {
			if b.invitations == nil {
				b.invitations = make(map[int]string)
			}
			b.invitations[id] = keyboard
		}
	case "sendRichMessage":
		b.sends++
		id = 100 + b.sends
		b.posts[address{chat, id}] = &post{id: id, payload: req.PostFormValue("rich_message")}
		if b.loseSend {
			b.loseSend = false
			return nil, io.ErrUnexpectedEOF
		}
	case "editMessageText":
		if _, ok := b.invitations[id]; ok && chat == chatA {
			if strings.Contains(req.PostFormValue("reply_markup"), "callback_data") {
				b.t.Fatal("closed invitation retained a button")
			}
			delete(b.invitations, id)
			break
		}
		b.edits++
		p := b.posts[address{chat, id}]
		if p == nil {
			return reply(`{"ok":false,"error_code":400,"description":"Bad Request: message to edit not found"}`), nil
		}
		p.edits++
		p.payload = req.PostFormValue("rich_message")
	default:
		b.t.Fatalf("unexpected Bot API method %q", method)
	}
	if result == "" {
		result = fmt.Sprintf(`{"message_id":%d,"chat":{"id":%d},"from":{"id":42,"is_bot":true}}`, id, chat)
	}
	return reply(`{"ok":true,"result":` + result + "}"), nil
}

func reply(body string) *http.Response {
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}
}

func (f *fixture) webhook(body string) {
	f.Helper()
	req := httptest.NewRequest(http.MethodPost, "https://localhost/telegram/webhook", strings.NewReader(body))
	req.Header.Set("X-Telegram-Bot-Api-Secret-Token", "synthetic")
	w := httptest.NewRecorder()
	f.inbox.Webhook("synthetic")(w, req)
	if w.Code != 200 {
		f.Fatalf("webhook: %d", w.Code)
	}
}

func (f *fixture) process(body string) {
	f.Helper()
	f.webhook(body)
	worked, err := f.inbox.ProcessOne(f.Context())
	check(f.T, err)
	if !worked {
		f.Fatal("update not processed")
	}
}

func callback(update int, chat int64, message int, game string) string {
	return fmt.Sprintf(`{"update_id":%d,"callback_query":{"id":"press-%d","from":{"id":5000000003},
        "message":{"chat":{"id":%d,"type":"group"},"message_id":%d,"date":1,"from":{"id":42,"is_bot":true}},
        "data":"j:%s"}}`, update, update, chat, message, strings.ReplaceAll(game, "-", ""))
}

func (f *fixture) depart(update int, user int64) {
	f.Helper()
	f.process(fmt.Sprintf(`{"update_id":%d,"chat_member":{"chat":{"id":%d,"type":"group"},"date":%d,
        "new_chat_member":{"status":"left","user":{"id":%d}}}}`, update, chatA, f.now.Unix()+1, user))
}

func TestRecoveryPublications(t *testing.T) {
	ctx := t.Context()
	f, db := source(t)
	captain, bot := f.login(dima), f.bot
	first, ids := f.publishBatch(north, captain, 4, "Кино", "Музыка", "Спорт")
	second, _ := f.publishBatch(north, captain, 4, "История")
	f.drain(f.pins)
	post := f.delivered(north, chatA, first)
	other := *f.delivered(north, chatA, second)
	if post.id == other.id || bot.sends != 2 || bot.edits != 0 || len(bot.notices) != 0 ||
		strings.Count(post.payload, "j:") != 3 || strings.Contains(post.payload, "История") ||
		strings.Count(other.payload, "j:") != 1 || !strings.Contains(other.payload, "История") {
		t.Fatal("expected exactly two independent publications")
	}
	f.process(callback(1, chatA, post.id, ids[1]))
	f.drain(f.pins)
	var registrationID string
	check(t, f.Pool.QueryRow(ctx, "SELECT id FROM registration WHERE game_id=$1 AND status='MAIN'", ids[1]).Scan(&registrationID))
	if f.delivered(north, chatA, first) != post || !strings.Contains(post.payload, "1/4 · Дима") || post.edits != 1 {
		t.Fatal("join did not update the first post in place")
	}
	f.leave(captain, ids[1], registrationID)
	f.drain(f.pins)
	if f.delivered(north, chatA, first) != post || strings.Contains(post.payload, "1/4") || post.edits != 2 {
		t.Fatal("leave did not update the first post in place")
	}

	// A repair during preparation must survive even if the worker has
	// already decided to skip an unchanged render.
	player := f.login(julia)
	f.leave(player, ids[1], f.join(player, ids[1], nil))
	worker := f.pins
	worker.Prepare = func(ctx context.Context, job delivery.Job) (delivery.Request, error) {
		req, err := f.pins.Prepare(ctx, job)
		check(t, err)
		_, err = f.RepairPublication(ctx, north, first, captain, command(""))
		return req, err
	}
	worked, err := worker.RunOnce(ctx)
	check(t, err)
	if !worked || bot.edits != 2 {
		t.Fatal("unchanged roster should not cause an edit")
	}
	f.drain(f.pins)
	if bot.edits != 3 || post.edits != 3 {
		t.Fatal("lost the concurrent repair")
	}

	// A pending, coalesced roster update can itself probe the deleted ID.
	delete(bot.posts, address{chatA, post.id})
	f.leave(player, ids[1], f.join(player, ids[1], nil))
	repair := command("")
	_, err = f.RepairPublication(ctx, north, first, captain, repair)
	check(t, err)
	worked, err = f.pins.RunOnce(ctx)
	check(t, err)
	if !worked || bot.edits != 4 || bot.sends != 2 {
		t.Fatal("expected a failed edit before replacement")
	}
	f.require("SELECT message_id IS NULL AND rendered_revision IS NULL FROM publication WHERE id=$1", first)
	f.Pool.Close()
	f = boot(t, db, bot, f.now)
	_, err = f.RepairPublication(ctx, north, first, captain, repair)
	check(t, err)
	f.join(player, ids[1], nil)
	f.tick()
	f.tick()
	replacement := f.delivered(north, chatA, first)
	if replacement.id == post.id || bot.sends != 3 || bot.edits != 4 || !strings.Contains(replacement.payload, "1/4 · Юля") {
		t.Fatal("expected exactly one replacement with the latest lineup")
	}

	_, err = f.SetBooking(ctx, north, ids[1], captain, command(`{"expectedVersion":2,"status":"REQUESTED","confirmedSeats":null}`))
	check(t, err)
	f.drain(f.pins)
	if !strings.Contains(replacement.payload, "Ждём ответ") {
		t.Fatal("booking not visible")
	}
	var newCaptain string
	check(t, f.Pool.QueryRow(ctx, `SELECT m.id FROM team_member m JOIN app_user u ON u.id=m.user_id
		WHERE m.team_id=$1 AND u.telegram_user_id=$2`, north, julia).Scan(&newCaptain))
	movedTo := f.now.Add(21 * 24 * time.Hour)
	_, err = f.EditGame(ctx, north, ids[2], captain, command(fmt.Sprintf(`{"expectedVersion":2,
		"confirmedStartsAt":%q,"fields":{"captainId":%q,"startsAt":%q,"venue":"Новый зал"}}`,
		f.now.Add(50*time.Hour).Format(time.RFC3339), newCaptain, movedTo.Format(time.RFC3339))))
	check(t, err)
	f.drain(f.pins)
	if !strings.Contains(replacement.payload, "Капитан Юля") || !strings.Contains(replacement.payload, "Новый зал") {
		t.Fatal("rescheduled game disappeared beyond the draft selection window")
	}
	for i, version := range []int{2, 3, 3} {
		_, err = f.CancelGame(ctx, north, ids[i], captain, command(fmt.Sprintf(`{"expectedVersion":%d,"reason":"Отмена"}`, version)))
		check(t, err)
		f.drain(f.pins)
		if f.delivered(north, chatA, first) != replacement || strings.Count(replacement.payload, "j:") != 2-i ||
			strings.Contains(replacement.payload, strings.ReplaceAll(ids[i], "-", "")) {
			t.Fatal("wrong buttons after cancellation")
		}
	}
	if !strings.Contains(replacement.payload, "Запись закрыта") || !strings.Contains(replacement.payload, "?startapp=north") ||
		strings.Contains(replacement.payload, "callback_data") {
		t.Fatal("expected only the closing text and the app link")
	}
	delete(bot.posts, address{chatA, replacement.id})
	_, err = f.RepairPublication(ctx, north, first, captain, command(""))
	check(t, err)
	f.drain(f.pins)
	check(t, f.pins.Refresh(ctx, ""))
	f.drain(f.pins)
	if bot.sends != 3 || len(bot.posts) != 1 || *f.delivered(north, chatA, second) != other {
		t.Fatal("closed post recreated or second publication changed")
	}
	f.require("SELECT NOT EXISTS(SELECT FROM delivery_job WHERE kind='REFRESH_PIN' AND status IN ('PENDING','LEASED','SENDING'))")
}

func TestRecoveryRestart(t *testing.T) {
	ctx := t.Context()
	f, db := source(t)
	captain := f.login(dima)
	a := f.publish(north, captain, 3)
	b := f.publish(bridges, f.login(5000000004), 2)
	f.drain(f.pins)
	bot := f.bot
	original := f.current(north, chatA)
	other := f.current(bridges, chatB)
	if !strings.Contains(original.payload, "j:"+strings.ReplaceAll(a, "-", "")) {
		t.Fatal("missing registration button")
	}
	press := callback(1, chatA, original.id, a)
	f.webhook(press)
	// answerCallbackQuery is the first I/O after the registration, outbox
	// and saved answer commit. Cancel the inbox worker at that exact point.
	work, stop := context.WithCancel(ctx)
	defer stop()
	bot.interrupt = stop
	if _, err := f.inbox.ProcessOne(work); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected interruption: %v", err)
	}
	f.require(`SELECT status='PROCESSING' AND callback_answer LIKE 'Ты в составе%'
        AND (SELECT count(*) FROM registration WHERE game_id=$1)=1
        AND (SELECT count(*) FROM delivery_job WHERE team_id=$2 AND kind='REFRESH_PIN' AND status='PENDING')=1
        FROM telegram_inbox WHERE update_id=1`, a, north)
	if bot.edits != 0 || len(bot.answers) != 0 {
		t.Fatal("interruption was too late")
	}
	f.Pool.Close()

	f = boot(t, db, bot, f.now)
	f.webhook(press)
	f.require(`SELECT status='PROCESSING' AND attempts=1 FROM telegram_inbox WHERE update_id=1`)
	// Expire only this worker's abandoned lease, without a wall-clock sleep.
	_, err := f.Pool.Exec(ctx, `UPDATE telegram_inbox SET lease_until=now() WHERE update_id=1 AND status='PROCESSING'`)
	check(t, err)
	worked, err := f.inbox.ProcessOne(ctx)
	check(t, err)
	if !worked {
		t.Fatal("lost callback")
	}
	f.process(press) // another redelivery after DONE can only replay the answer
	f.tick()
	f.current(north, chatA)
	f.require(`SELECT status='DONE' AND attempts=3 FROM telegram_inbox WHERE update_id=1`)
	f.require(`SELECT count(*)=1 AND min(status)='MAIN' AND min(queue_seq)=1 FROM registration WHERE game_id=$1`, a)
	if len(bot.answers) != 2 || bot.answers[0] != bot.answers[1] || !strings.Contains(bot.answers[0], "Ты в составе") ||
		bot.sends != 2 || bot.edits != 1 || !strings.Contains(original.payload, "Дима") {
		t.Fatal("callback replay changed the roster or duplicated the post")
	}
	t.Log("restart: one registration, same post, original callback answer replayed")

	delete(bot.posts, address{chatA, original.id})
	rights := func(update int, allowed bool) {
		f.process(fmt.Sprintf(`{"update_id":%d,"my_chat_member":{"chat":{"id":%d,"type":"group"},"date":%d,
            "new_chat_member":{"user":{"id":42,"is_bot":true},"status":"administrator","can_send_messages":%t}}}`,
			update, chatA, f.now.Unix()+int64(update), allowed))
	}
	rights(2, false)
	if f.pin(north, "FAILED").CanPin {
		t.Fatal("delivery survived revocation of send rights")
	}
	_, err = f.RepairPin(ctx, north, captain, command(""))
	check(t, err)
	if !strings.Contains(other.payload, "j:"+strings.ReplaceAll(b, "-", "")) || strings.Contains(other.payload, "j:"+strings.ReplaceAll(a, "-", "")) {
		t.Fatal("wrong registration button in the second chat")
	}
	f.process(callback(3, chatB, other.id, b))
	f.tick()
	f.current(bridges, chatB)
	f.require(`SELECT count(*)=1 FROM registration WHERE game_id=$1 AND status='MAIN'`, b)
	if !strings.Contains(other.payload, "Дима") || len(bot.posts) != 1 || bot.edits != 2 {
		t.Fatal("permission loss blocked the second chat or allowed an edit")
	}
	rights(4, true)
	bot.loseSend = true
	f.drain(f.pins)
	old := f.pin(north, "UNKNOWN")
	recovered := bot.posts[address{chatA, 100 + bot.sends}]
	if recovered == nil || bot.sends != 3 || bot.edits != 3 {
		t.Fatal("lost response was not isolated")
	}
	// A new revision cannot bypass UNKNOWN, even when its own job is ready.
	f.join(f.login(julia), a, nil)
	f.tick()
	f.process(fmt.Sprintf(`{"update_id":5,"message":{"chat":{"id":%d,"type":"group"},"migrate_to_chat_id":%d}}`, chatA, moved))
	// The operator locates the accepted replacement under a new number.
	delete(bot.posts, address{chatA, recovered.id})
	recovered.id = 405
	bot.posts[address{moved, recovered.id}] = recovered
	f.tick()
	current := f.pin(north, "UNKNOWN")
	if current.ScheduleRevision <= old.ScheduleRevision {
		t.Fatal("registration did not advance the schedule while blocked")
	}
	if err := f.found(captain, old, recovered.id); !errors.Is(err, games.ErrPinUnknown) {
		t.Fatalf("stale decision: %v", err)
	}
	if bot.sends != 3 || bot.edits != 3 {
		t.Fatal("unreviewed post retried")
	}
	check(t, f.found(captain, current, recovered.id))
	f.tick()
	f.tick()
	f.current(north, moved)
	f.current(bridges, chatB)
	f.require(`SELECT chat_id=$2 AND migrated_from_chat_id=$3 AND (SELECT count(*) FROM registration WHERE game_id=$4)=2 FROM team WHERE id=$1`, north, moved, chatA, a)
	if !strings.Contains(recovered.payload, "Юля") || bot.sends != 3 || bot.edits != 4 || len(bot.notices) != 0 {
		t.Fatal("reconciliation did not preserve a single schedule per chat")
	}
	t.Log("rights restored, second chat served, UNKNOWN reviewed in migrated chat, no duplicate posts")
}

func registration(actor identity.Actor, game string) roster.Command {
	return roster.Command{Caller: roster.Session(actor), TeamID: north, GameID: game, Key: uuid.NewString()}
}

func (f *fixture) join(actor identity.Actor, game string, add *roster.Addition) string {
	f.Helper()
	service := roster.Service{DB: f.Pool, Access: f.Access}
	got, err := service.Join(f.Context(), roster.JoinCommand{Command: registration(actor, game), Add: add})
	check(f.T, err)
	return got.Registration.ID
}

func (f *fixture) leave(actor identity.Actor, game, id string) {
	f.Helper()
	service := roster.Service{DB: f.Pool, Access: f.Access}
	_, err := service.Leave(f.Context(), roster.LeaveCommand{Command: registration(actor, game), RegistrationID: id, ExpectedStatus: "MAIN"})
	check(f.T, err)
}

// Include the private LEFT history and queue sequence, which the public
// snapshot intentionally omits. Never print the contents to the test log.
func (f *fixture) history() string {
	f.Helper()
	var history string
	check(f.T, f.Pool.QueryRow(f.Context(), `SELECT jsonb_build_array(
        (SELECT jsonb_agg(g ORDER BY id) FROM game g),
        (SELECT jsonb_agg(r ORDER BY game_id,queue_seq) FROM registration r),
        (SELECT jsonb_agg(gr ORDER BY game_id) FROM game_result gr),
        (SELECT jsonb_agg(a ORDER BY game_id,registration_id) FROM game_attendance a),
        (SELECT jsonb_agg(jsonb_build_array(id,team_id,user_id,active,role,display_name) ORDER BY id) FROM team_member)
    )::text`).Scan(&history))
	return history
}

func (f *fixture) archive(actor identity.Actor, mine bool) games.Game {
	f.Helper()
	page, err := f.PlayerGames(f.Context(), actor, games.ScheduleFilter{TeamID: north, Archive: true, Mine: mine, Limit: 20})
	check(f.T, err)
	if len(page) != 1 {
		f.Fatalf("archive mine=%v: got %d games, want 1", mine, len(page))
	}
	return page[0].Game
}

func TestRecoveryHeldSeat(t *testing.T) {
	ctx := t.Context()
	const interrupted = 23
	if os.Getenv("QUIZZY_TEST_CRASH_EDIT") == "1" {
		// The parent supplies its disposable container over a private pipe.
		// Known-message edits stay LEASED during I/O. Exit before the
		// response can be recorded or the worker can release its lease.
		dsn, err := io.ReadAll(os.Stdin)
		check(t, err)
		pool, err := storage.Open(ctx, string(dsn))
		check(t, err)
		worker := delivery.Worker{Pool: pool, Kind: "REFRESH_PIN", Prepare: func(_ context.Context, job delivery.Job) (delivery.Request, error) {
			if job.PinMessageID == 0 {
				t.Fatal("wanted an edit of an existing publication")
			}
			return delivery.Request{Edit: true, Send: func(context.Context) (int64, error) {
				os.Exit(interrupted)
				return 0, nil
			}}, nil
		}}
		_, err = worker.RunOnce(ctx)
		t.Fatalf("edit did not reach the crash point: %v", err)
	}

	f, db := source(t)
	captain, bot := f.login(dima), f.bot
	archiveID, past := f.publishBatch(north, captain, 4, "Кино")
	f.join(captain, past[0], nil)
	f.drain(f.pins)
	_, err := f.Pool.Exec(ctx, "UPDATE game SET starts_at=now()-interval '4 hours' WHERE id=$1", past[0])
	check(t, err)
	check(t, f.ProcessLifecycle(ctx))
	f.drain(f.pins)
	closed := *f.delivered(north, chatA, archiveID)
	result := func(version int, total string) games.Command {
		return command(fmt.Sprintf(`{"expectedVersion":%d,"attendedRegistrationIds":[],"score":48.5,"place":3,"totalTeams":%s}`, version, total))
	}
	_, err = f.SaveResult(ctx, north, past[0], captain, result(0, "null"))
	check(t, err)
	final := result(1, "25")
	_, err = f.SaveResult(ctx, north, past[0], captain, final)
	check(t, err)
	archived := f.archive(captain, true)
	if archived.Result == nil || archived.Result.Version != 2 {
		t.Fatal("missing corrected result")
	}

	batch, active := f.publishBatch(north, captain, 2, "Музыка")
	id := active[0]
	_, err = f.Pool.Exec(ctx, "UPDATE game SET starts_at=now()+interval '23 hours 59 minutes' WHERE id=$1", id)
	check(t, err)
	player := f.login(julia)
	main := f.join(player, id, nil)
	f.join(f.login(5000000010), id, nil)
	head := f.join(captain, id, nil)
	next := f.join(f.login(peter), id, nil)
	f.drain(f.pins)
	post := f.delivered(north, chatA, batch)
	f.leave(player, id, main)
	f.now = f.now.Add(time.Minute)
	f.drain(f.notices)
	var offer string
	var message int
	check(t, f.Pool.QueryRow(ctx, `SELECT r.seat_offer_id,m.message_id FROM registration r
		JOIN seat_offer_message m ON m.dedupe_key='seat-offer:'||r.seat_offer_id
		WHERE r.id=$1 AND m.chat_id=$2`, head, chatA).Scan(&offer, &message))
	if len(bot.invitations) != 1 || !strings.Contains(bot.invitations[message], "a:"+strings.ReplaceAll(offer, "-", "")) {
		t.Fatal("missing invitation to the first waiter")
	}
	history, edits, notices := f.history(), bot.edits, len(bot.notices)
	f.Pool.Close()
	dsn, err := db.ConnectionString(ctx, "sslmode=disable")
	check(t, err)
	exe, err := os.Executable()
	check(t, err)
	child := exec.CommandContext(ctx, exe, "-test.run=^TestRecoveryHeldSeat$")
	child.Env = append(os.Environ(), "QUIZZY_TEST_CRASH_EDIT=1")
	child.Stdin = strings.NewReader(dsn)
	var exit *exec.ExitError
	if err = child.Run(); !errors.As(err, &exit) || exit.ExitCode() != interrupted {
		t.Fatalf("unexpected worker exit: %v", err)
	}

	f = boot(t, restore(t, db), bot, f.now)
	f.require(`SELECT count(*)=1 FROM delivery_job WHERE kind='REFRESH_PIN' AND publication_id=$1
		AND status='UNKNOWN' AND lease_until IS NULL AND attempts=1`, batch)
	if _, err := f.GetGame(ctx, north, id, captain); !errors.Is(err, identity.ErrExpired) {
		t.Fatalf("restored session: %v", err)
	}
	f.tick()
	f.tick()
	f.process(callback(10, chatA, post.id, id))
	f.process(callback(11, chatA, closed.id, id))
	if len(bot.answers) != 2 || !strings.Contains(bot.answers[0], "больше не действует") || bot.answers[1] != bot.answers[0] {
		t.Fatal("unreviewed or cross-publication button accepted")
	}
	captain = f.login(dima)
	if _, err := f.SaveResult(ctx, north, past[0], captain, result(1, "26")); !errors.Is(err, games.ErrVersion) {
		t.Fatalf("stale result after restore: %v", err)
	}
	_, err = f.SaveResult(ctx, north, past[0], captain, final)
	check(t, err)
	if !reflect.DeepEqual(f.archive(captain, true), archived) || f.history() != history ||
		bot.sends != 2 || bot.edits != edits || len(bot.notices) != notices {
		t.Fatal("restore changed history, queue, roles or messages before review")
	}
	posts, err := f.ListPublications(ctx, north, captain)
	check(t, err)
	if len(posts) != 2 || posts[0].ID != batch || posts[0].Delivery.Review == nil || posts[1].ID != archiveID {
		t.Fatal("expected review of only the interrupted publication")
	}
	review := posts[0].Delivery.Review
	found := func(messageID int) games.Command {
		return command(fmt.Sprintf(`{"decision":"FOUND","jobId":%q,"attempt":%d,"messageId":%d}`, review.JobID, review.Attempt, messageID))
	}
	if _, err = f.RepairPublication(ctx, north, batch, captain, found(closed.id)); !errors.Is(err, games.ErrPinUnknown) {
		t.Fatalf("reused the archive address: %v", err)
	}
	repair := found(post.id)
	for range 2 {
		_, err = f.RepairPublication(ctx, north, batch, captain, repair)
		check(t, err)
		f.tick()
	}
	if f.delivered(north, chatA, batch) != post || bot.edits != edits+1 || len(bot.notices) != notices {
		t.Fatal("expected a single in-place repair and no new invitation")
	}
	svc := roster.Service{DB: f.Pool, Access: f.Access}
	held, err := svc.SeatOffers(ctx, registration(captain, id))
	check(t, err)
	if len(held) != 1 || held[0].OfferID != offer || held[0].RegistrationID != head || !held[0].CanAccept {
		t.Fatal("offer identity or authority lost")
	}
	pass := roster.OfferCommand{Command: registration(captain, id), OfferID: offer}
	for range 2 {
		_, err = svc.PassOffer(ctx, pass)
		check(t, err)
		f.tick()
	}
	stale := strings.Replace(callback(12, chatA, message, offer), `"j:`, `"a:`, 1)
	f.process(stale)
	f.process(stale)
	f.tick()
	f.require(`SELECT (SELECT status='LEFT' AND seat_offer_id IS NULL FROM registration WHERE id=$1)
		AND (SELECT status='WAITLIST' AND seat_offer_id IS NOT NULL AND seat_offer_id<>$3 FROM registration WHERE id=$2)
		AND (SELECT count(*)=1 FROM registration WHERE game_id=$4 AND status='MAIN')
		AND (SELECT count(*)=2 FROM delivery_job WHERE kind='SEAT_OFFER' AND status='SENT')
		AND NOT EXISTS (SELECT FROM delivery_job WHERE kind='PROMOTED')`, head, next, offer, id)
	if len(bot.answers) != 4 || bot.answers[2] != bot.answers[0] || bot.answers[3] != bot.answers[0] ||
		bot.sends != 2 || len(bot.notices) != notices+1 || len(bot.invitations) != 1 || bot.invitations[message] != "" ||
		*f.delivered(north, chatA, archiveID) != closed || f.delivered(north, chatA, batch) != post {
		t.Fatal("old answer bypassed the queue or duplicated a message")
	}
	t.Log("interrupted edit: two posts, one repair, result v2, one hold transferred, obsolete buttons rejected")
}

func TestRecoveryArchive(t *testing.T) {
	ctx := t.Context()
	f, db := source(t)
	// The only admin leaves. A verified Telegram administrator recovers
	// management, without gaining the captain's right to save results.
	f.depart(1, 5000000005)
	testutil.SetupInviter(t, f.Pool, peter)
	f.now = f.now.Add(time.Minute)
	f.process(fmt.Sprintf(`{"update_id":2,"message":{"chat":{"id":%d,"type":"group"},"from":{"id":%d},"text":"/setup"}}`, chatA, peter))
	f.require(`SELECT count(*)=1 FROM audit_log WHERE action='ADMIN_RECOVERED' AND team_id=$1`, north)
	captain := f.login(dima)
	former := f.login(julia)
	id := f.publish(north, captain, 8)
	f.leave(former, id, f.join(former, id, nil))
	f.leave(captain, id, f.join(captain, id, nil))
	missed := f.join(captain, id, nil)
	guest := f.join(captain, id, &roster.Addition{GuestName: "Гость"})
	attended := []string{guest}
	for user := int64(5000000010); user <= 5000000015; user++ {
		attended = append(attended, f.join(f.login(user), id, nil))
	}
	reserve := f.join(f.login(peter), id, nil)
	last := f.join(f.login(5000000016), id, nil)
	f.drain(f.pins)
	post := f.current(north, chatA)
	if !strings.Contains(post.payload, "Кино") {
		t.Fatal("missing initial schedule")
	}
	f.require(`SELECT count(*)=2 FROM delivery_job WHERE kind='REMINDER' AND status='PENDING'`)
	f.now = f.now.Add(48 * time.Hour)
	check(t, f.ProcessLifecycle(ctx))
	f.require(`SELECT status='PUBLISHED' AND roster_frozen_at=starts_at FROM game WHERE id=$1`, id)
	f.now = f.now.Add(3 * time.Hour)
	check(t, f.ProcessLifecycle(ctx))
	captain = f.login(dima)
	result := func(version int, total string) games.Command {
		ids, err := json.Marshal(attended)
		check(t, err)
		return command(fmt.Sprintf(`{"expectedVersion":%d,"attendedRegistrationIds":%s,"score":48.5,"place":3,"totalTeams":%s}`, version, ids, total))
	}
	_, err := f.SaveResult(ctx, north, id, captain, result(0, "null"))
	check(t, err)
	first := f.archive(captain, true).Result
	if first == nil || len(first.AttendedRegistrationIDs) != 7 || first.TotalTeams != nil || first.Place == nil || *first.Place != 3 {
		t.Fatal("wrong first result")
	}
	attended = append(attended, reserve)
	final := result(1, "25")
	saved, err := f.SaveResult(ctx, north, id, captain, final)
	check(t, err)
	before, err := f.GetGame(ctx, north, id, captain)
	check(t, err)
	if before.Snapshot == nil || before.Game.Status != "FINISHED" || !before.Game.CanEditResult || before.Game.Conditions.Title != "Кино" {
		t.Fatal("missing finished game or edit rights")
	}
	lineup := before.Snapshot.Lineup
	if len(lineup.Main) != 8 || len(lineup.Waitlist) != 2 || lineup.Main[0].RegistrationID != missed ||
		lineup.Main[0].DisplayName != "Дима" || lineup.Main[1].MemberID != nil || lineup.Main[1].DisplayName != "Гость" ||
		lineup.Waitlist[0].RegistrationID != reserve || lineup.Waitlist[0].DisplayName != "Петя" ||
		lineup.Waitlist[1].RegistrationID != last || lineup.Waitlist[1].DisplayName != "Игрок 16" {
		t.Fatal("unexpected frozen roster")
	}
	f.require(`SELECT count(*)=12 AND count(*) FILTER(WHERE status='LEFT')=2 FROM registration`)
	history := f.history()
	f.pin(north, "PENDING")
	f.Pool.Close()

	// Take the backup after SaveResult and before the pending edit. No
	// migrations, inserts or reconstruction of service state on the target.
	restored := restore(t, db)
	f = boot(t, restored, f.bot, f.now)
	if _, err = f.GetGame(ctx, north, id, captain); !errors.Is(err, identity.ErrExpired) {
		t.Fatalf("old session survived quarantine: %v", err)
	}
	f.require(`SELECT (SELECT count(*) FROM team)=2 AND (SELECT count(*) FROM game)=1
        AND NOT EXISTS (SELECT FROM telegram_inbox WHERE status<>'DONE')
        AND (SELECT count(*) FROM delivery_job WHERE kind='REMINDER' AND status='SUPERSEDED')=2`)
	f.now = f.now.AddDate(0, 1, 0)
	f.tick()
	review := f.pin(north, "UNKNOWN")
	if f.bot.edits != 0 || f.bot.sends != 1 {
		t.Fatal("unreviewed restored post delivered")
	}
	captain = f.login(dima)
	check(t, f.found(captain, review, post.id))
	f.tick()
	f.tick()
	f.current(north, chatA)
	if !strings.Contains(post.payload, "Запись закрыта") || strings.Contains(post.payload, "Кино") ||
		f.bot.sends != 1 || f.bot.edits != 1 || len(f.bot.notices) != 1 ||
		!strings.Contains(f.bot.notices[0], f.MiniAppURL+"?startapp=north") {
		t.Fatal("restored post stale, duplicated or old messages sent")
	}
	f.require(`SELECT NOT EXISTS(SELECT FROM delivery_job WHERE status NOT IN ('SENT','SUPERSEDED'))`)
	after, err := f.GetGame(ctx, north, id, captain)
	check(t, err)
	if !reflect.DeepEqual(before, after) || !reflect.DeepEqual(f.archive(captain, true), after.Game) ||
		!reflect.DeepEqual(f.archive(captain, false), after.Game) {
		t.Fatal("archive changed after restore")
	}
	r := after.Game.Result
	slices.Sort(attended)
	if r == nil || r.Version != 2 || r.Score == nil || *r.Score != "48.5" || r.Place == nil || *r.Place != 3 ||
		r.TotalTeams == nil || *r.TotalTeams != 25 || !slices.Equal(r.AttendedRegistrationIDs, attended) {
		t.Fatal("confirmed score, place or attendance lost")
	}
	left := f.archive(f.login(julia), true)
	if left.ID != id || !strings.Contains(string(left.MyRegistration), `"LEFT"`) || left.CanEditResult {
		t.Fatal("lost LEFT or elevated player")
	}
	admin := f.login(peter)
	if _, err = f.Access.RequireAccess(ctx, north, admin.UserID, teams.ChangeRoles); err != nil {
		t.Fatal(err)
	}
	if _, err = f.SaveResult(ctx, north, id, admin, result(2, "25")); !errors.Is(err, teams.ErrRoleRequired) {
		t.Fatalf("admin changed result: %v", err)
	}
	if _, err = f.Access.RequireAccess(ctx, bridges, captain.UserID, teams.ManageTeam); !errors.Is(err, teams.ErrRoleRequired) {
		t.Fatalf("cross-team authority: %v", err)
	}
	if _, err = f.GetGame(ctx, north, id, f.login(5000000004)); !errors.Is(err, teams.ErrNotFound) {
		t.Fatalf("foreign archive: %v", err)
	}
	replay, err := f.SaveResult(ctx, north, id, captain, final)
	check(t, err)
	if !reflect.DeepEqual(replay, saved) || f.history() != history {
		t.Fatal("restore or replay changed history or roles")
	}
	t.Log("pg_dump → pg_restore → quarantine → +1 month: 1 finished game, 8 main, 2 waiting, 2 LEFT, 8 attended, 48.5 points, place 3/25, roles preserved")
	t.Log("1 closed post, 0 reminder or notification sends")
}

func TestRecoveryCancellation(t *testing.T) {
	ctx := t.Context()
	f, db := source(t)
	captain := f.login(dima)
	id := f.publish(north, captain, 2)
	player := f.login(julia)
	main := f.join(player, id, nil)
	f.join(captain, id, &roster.Addition{GuestName: "Гость"})
	reserve := f.join(f.login(peter), id, nil)
	f.drain(f.pins)
	post := f.current(north, chatA)
	click := callback(1, chatA, post.id, id)
	f.now = f.now.Add(24 * time.Hour)
	captain = f.login(dima)
	player = f.login(julia)
	cancel := command(`{"expectedVersion":2,"reason":"Площадка закрыта"}`)
	cancelled, err := f.CancelGame(ctx, north, id, captain, cancel)
	check(t, err)
	f.process(click)
	if !slices.Equal(f.bot.answers, []string{"Игра отменена"}) {
		t.Fatal("old button did not report cancellation")
	}
	_, err = f.EditGame(ctx, north, id, captain, command(`{"expectedVersion":3,"fields":{"venue":"Новая"}}`))
	if !errors.Is(err, games.ErrState) {
		t.Fatalf("cancelled game editable: %v", err)
	}
	f.depart(2, julia)
	if _, err = f.GetGame(ctx, north, id, player); !errors.Is(err, teams.ErrNotFound) {
		t.Fatalf("departed player still has access: %v", err)
	}
	f.Pool.Close()
	f = boot(t, db, f.bot, f.now)
	_, err = f.CancelGame(ctx, north, id, captain, cancel)
	check(t, err)
	f.tick()
	f.current(north, chatA)
	if f.bot.edits != 1 || !strings.Contains(post.payload, "Запись закрыта") || len(f.bot.notices) != 1 ||
		!strings.Contains(f.bot.notices[0], "Площадка закрыта") || !strings.Contains(f.bot.notices[0], "Резерв") {
		t.Fatal("expected only the cancellation notice and an in-place schedule edit")
	}
	// This backup already has a delivered revision. Refresh fills gaps but
	// the calendar window can move without a revision change. Follow the
	// runbook and explicitly reconcile the known post after the outage.
	f.Pool.Close()
	f = boot(t, restore(t, db), f.bot, f.now)
	f.now = f.now.AddDate(0, 1, 0)
	captain = f.login(dima)
	_, err = f.RepairPin(ctx, north, captain, command(""))
	check(t, err)
	f.tick()
	f.tick()
	f.current(north, chatA)
	after, err := f.GetGame(ctx, north, id, captain)
	check(t, err)
	if !reflect.DeepEqual(cancelled, after) || after.Game.Status != "CANCELLED" || after.Game.CancellationReason == nil ||
		*after.Game.CancellationReason != "Площадка закрыта" || after.Snapshot == nil || len(after.Snapshot.Lineup.Main) != 2 ||
		after.Snapshot.Lineup.Main[0].RegistrationID != main || len(after.Snapshot.Lineup.Waitlist) != 1 ||
		after.Snapshot.Lineup.Waitlist[0].RegistrationID != reserve {
		t.Fatal("cancellation lost its reason or frozen lineup")
	}
	f.require(`SELECT (SELECT count(*) FROM registration)=3 AND
        (SELECT status FROM registration WHERE id=$1)='MAIN' AND (SELECT status FROM registration WHERE id=$2)='WAITLIST'
        AND NOT EXISTS(SELECT FROM delivery_job WHERE kind='PROMOTED')
        AND (SELECT count(*) FROM delivery_job WHERE kind='REMINDER' AND status='SUPERSEDED')=2`, main, reserve)
	if f.bot.sends != 1 || f.bot.edits != 2 || len(f.bot.notices) != 1 {
		t.Fatal("duplicate cancellation or schedule after restoring a delivered revision")
	}
	t.Log("cancellation: lineup and reason intact, one notice, no promotion or reminders")
}

func TestRecoveryReminders(t *testing.T) {
	f, db := source(t)
	// Keep an already-due manual request and two real, still-future
	// automatic slots in the same dump. No notification worker yet.
	f.now = f.now.Add(-5 * time.Minute)
	captain := f.login(dima)
	id := f.publish(north, captain, 2)
	f.join(captain, id, nil)
	f.drain(f.pins)
	_, err := f.SendReminder(t.Context(), north, id, captain, command(""))
	check(t, err)
	f.require(`SELECT count(*)=3 AND count(*) FILTER(WHERE run_at<=now())=1 FROM delivery_job
        WHERE kind='REMINDER' AND status='PENDING'`)
	f.Pool.Close()
	f = boot(t, restore(t, db), f.bot, f.now)
	f.require(`SELECT count(*) FILTER(WHERE status='PENDING')=2 AND
        count(*) FILTER(WHERE payload->>'ruleId' LIKE 'manual:%' AND status='SUPERSEDED')=1
        FROM delivery_job WHERE kind='REMINDER'`)
	// Both scheduled slots fall due while the app is offline. The game
	// starts in one hour, so only the most recent reminder is useful.
	f.now = f.now.Add(47 * time.Hour)
	f.tick()
	f.tick()
	f.require(`SELECT count(*) FILTER(WHERE status='SENT' AND payload->>'ruleId'='twoHoursBefore')=1
        AND count(*) FILTER(WHERE status='SUPERSEDED')=2 FROM delivery_job WHERE kind='REMINDER'`)
	f.now = f.now.AddDate(0, 1, 0)
	// Simulate a gap in the restored outbox. Refresh must reconstruct only
	// the missing revision, leaving the known Telegram message in place.
	check(t, f.ProcessLifecycle(t.Context()))
	lost, err := f.Pool.Exec(t.Context(), `DELETE FROM delivery_job
		WHERE team_id=$1 AND kind='REFRESH_PIN' AND status='PENDING' AND attempts=0`, north)
	check(t, err)
	if lost.RowsAffected() != 1 {
		t.Fatal("expected one pending archive edit")
	}
	f.tick()
	f.tick()
	f.current(north, chatA)
	if f.bot.sends != 1 || f.bot.edits != 1 {
		t.Fatal("failed to fill the missing publication revision exactly once")
	}
	if len(f.bot.notices) != 2 {
		t.Fatalf("want one reminder and one booking check, got %d notices", len(f.bot.notices))
	}
	reminder, booking := f.bot.notices[0], f.bot.notices[1]
	if strings.Contains(reminder, "Проверь бронь") {
		reminder, booking = booking, reminder
	}
	if !strings.Contains(booking, "Проверь бронь") || strings.Contains(reminder, "Проверь бронь") ||
		!strings.Contains(reminder, "Дима") || !strings.Contains(reminder, "Кино") {
		t.Fatal("missed reminders replayed or latest slot lost")
	}
	t.Log("3 queued reminders: overdue manual retired, latest automatic slot delivered once, one separate booking check")
}
