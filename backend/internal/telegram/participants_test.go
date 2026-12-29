package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"github.com/jackc/pgx/v5"

	"github.com/LedLimon/quizzy/backend/internal/storage"
	"github.com/LedLimon/quizzy/backend/internal/teams"
	"github.com/LedLimon/quizzy/backend/internal/testutil"
)

type fakeParticipants struct {
	group   func(int64) (*tg.MessagesChatFull, error)
	channel func(*tg.ChannelsGetParticipantsRequest) (tg.ChannelsChannelParticipantsClass, error)
}

func (f fakeParticipants) MessagesGetFullChat(_ context.Context, id int64) (*tg.MessagesChatFull, error) {
	return f.group(id)
}

func (f fakeParticipants) ChannelsGetParticipants(_ context.Context, r *tg.ChannelsGetParticipantsRequest) (tg.ChannelsChannelParticipantsClass, error) {
	return f.channel(r)
}

func groupPage(id int64, users ...tg.UserClass) *tg.MessagesChatFull {
	list := &tg.ChatParticipants{ChatID: id}
	for _, u := range users {
		list.Participants = append(list.Participants, &tg.ChatParticipant{UserID: u.GetID()})
	}
	return &tg.MessagesChatFull{FullChat: &tg.ChatFull{ID: id, Participants: list}, Users: users}
}

func TestParticipantFiltering(t *testing.T) {
	ctx := t.Context()
	users := []tg.UserClass{
		&tg.User{ID: 1, FirstName: "Игрок", LastName: "А"},
		&tg.User{ID: 2, FirstName: "Бот", Bot: true},
		&tg.User{ID: 3, FirstName: "Удалён", Deleted: true},
		&tg.UserEmpty{ID: 4},
	}
	api := fakeParticipants{
		group: func(id int64) (*tg.MessagesChatFull, error) {
			if id != 77 {
				t.Fatal(id)
			}
			g := groupPage(id, users...)
			g.Users = append(g.Users, &tg.User{ID: 5, FirstName: "Пригласил"})
			return g, nil
		},
		channel: func(r *tg.ChannelsGetParticipantsRequest) (tg.ChannelsChannelParticipantsClass, error) {
			channel := r.Channel.(*tg.InputChannel)
			if _, ok := r.Filter.(*tg.ChannelParticipantsRecent); !ok || channel.ChannelID != 77 || channel.AccessHash != 0 || r.Limit != 200 || r.Offset != 0 {
				t.Fatal("wrong participants request")
			}
			return &tg.ChannelsChannelParticipants{Count: 50, Participants: []tg.ChannelParticipantClass{
				&tg.ChannelParticipantCreator{UserID: 1}, &tg.ChannelParticipantAdmin{UserID: 2},
				&tg.ChannelParticipant{UserID: 3}, &tg.ChannelParticipant{UserID: 4},
				&tg.ChannelParticipantLeft{Peer: &tg.PeerUser{UserID: 5}},
				&tg.ChannelParticipantBanned{Peer: &tg.PeerUser{UserID: 6}, Left: true},
			}, Users: append(users, &tg.User{ID: 5, FirstName: "Вышел"}, &tg.User{ID: 6, FirstName: "Исключён"})}, nil
		},
	}
	for chat, want := range map[int64]int{-77: 0, -1000000000077: 6} {
		page, next, err := participants(ctx, api, chat, 0)
		if err != nil || next != want || !reflect.DeepEqual(page, []teams.Participant{{ID: 1, Name: "Игрок А"}}) {
			t.Fatalf("chat=%d page=%+v next=%d err=%v", chat, page, next, err)
		}
	}
	for _, invalid := range []int64{0, 77, -channelBase, -2000000000000} {
		if _, _, err := participants(ctx, api, invalid, 0); err == nil {
			t.Fatal("accepted invalid peer")
		}
	}
	api.group = func(id int64) (*tg.MessagesChatFull, error) {
		return &tg.MessagesChatFull{FullChat: &tg.ChatFull{ID: id, Participants: &tg.ChatParticipantsForbidden{ChatID: id}}, Users: users}, nil
	}
	if page, _, err := participants(ctx, api, -77, 0); err == nil || len(page) > 0 {
		t.Fatal("used forbidden list")
	}
}

func TestParticipantImport(t *testing.T) {
	ctx := t.Context()
	pool, err := storage.Open(ctx, testutil.Postgres(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := storage.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	const group, super int64 = -77, -1000000000088
	var replies int
	bot := Client{BotID: 42, Membership: Membership{Token: "test", TestChatIDs: map[int64]bool{group: true, super: true},
		Transport: transport(func(r *http.Request) (*http.Response, error) {
			id := r.PostFormValue("chat_id")
			switch r.URL.Path {
			case "/bottest/getChat":
				kind := "group"
				if id == decimal(super) {
					kind = "supergroup"
				}
				return reply(fmt.Sprintf(`{"id":%s,"type":%q,"title":"Команда"}`, id, kind))
			case "/bottest/getChatMember":
				if r.PostFormValue("user_id") == "42" {
					return reply(`{"user":{"id":42,"is_bot":true},"status":"administrator"}`)
				}
				return reply(`{"user":{"id":10,"first_name":"Админ"},"status":"creator"}`)
			case "/bottest/sendMessage":
				if !strings.Contains(r.PostFormValue("text"), "?startapp=") {
					t.Fatal("missing team link")
				}
				replies++
				return reply(`{"message_id":12}`)
			}
			t.Fatalf("unexpected call %s", r.URL.Path)
			return nil, unavailable
		})}}
	inbox := Updates{Pool: pool, Client: bot, MiniAppURL: "https://t.me/quiz_bot/quiz",
		Teams: teams.Connector{Pool: pool, Telegram: bot, ImportBotID: 42, Now: time.Now}}
	check := func(sql string, args ...any) {
		t.Helper()
		var ok bool
		if err := pool.QueryRow(ctx, sql, args...).Scan(&ok); err != nil || !ok {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	process := func(u update) {
		t.Helper()
		if err := inbox.save(ctx, u); err != nil {
			t.Fatal(err)
		}
		if ok, err := inbox.ProcessOne(ctx); !ok || err != nil {
			t.Fatalf("inbox %v %v", ok, err)
		}
	}
	setup := func(id, chatID int64) {
		t.Helper()
		before := replies
		kind := "group"
		if chatID == super {
			kind = "supergroup"
		}
		process(update{ID: &id, Message: &message{Text: "/setup", Chat: chat{ID: chatID, Type: kind}, From: user{ID: 10}}})
		if replies != before+1 {
			t.Fatal("setup did not return link immediately")
		}
	}
	at := time.Now().Unix() + 1
	event := func(id, user int64, old, status string) {
		t.Helper()
		var u update
		body := fmt.Sprintf(`{"update_id":%d,"chat_member":{"chat":{"id":-77,"type":"group"},"date":%d,
            "old_chat_member":{"user":{"id":%d},"status":%q},
            "new_chat_member":{"user":{"id":%d,"first_name":"Имя","last_name":"Из чата"},"status":%q}}}`, id, at, user, old, user, status)
		if err := json.Unmarshal([]byte(body), &u); err != nil {
			t.Fatal(err)
		}
		process(u)
	}
	var api fakeParticipants
	worker := ParticipantWorker{pool: pool, bot: bot, connect: func(ctx context.Context, read func(context.Context, participantRPC) error) error {
		return read(ctx, api)
	}}
	run := func(want error) {
		t.Helper()
		if worked, err := worker.process(ctx); !worked || !errors.Is(err, want) {
			t.Fatalf("import worked=%v err=%v, want %v", worked, err, want)
		}
	}

	setup(1, group)
	started, release := make(chan struct{}), make(chan struct{})
	api.group = func(id int64) (*tg.MessagesChatFull, error) {
		close(started)
		select {
		case <-release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return groupPage(id, &tg.User{ID: 10, FirstName: "Другое"}, &tg.User{ID: 11, FirstName: "Вышел"},
			&tg.User{ID: 12, FirstName: "Устарело"}, &tg.User{ID: 13, FirstName: "Игрок"}), nil
	}
	done := make(chan error, 1)
	go func() { _, err := worker.process(ctx); done <- err }()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("did not start: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("reader stalled")
	}
	check("SELECT count(*)=1 AND bool_and(role='ADMIN' AND display_name='Админ') FROM team_member")
	event(3, 11, "member", "left")
	event(2, 11, "left", "member") // reordered older join
	event(4, 12, "left", "administrator")
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	check(`SELECT count(*)=3 AND count(*) FILTER (WHERE m.role='PLAYER')=2
        AND bool_and(NOT u.can_dm AND u.username IS NULL)
        AND bool_and(m.display_name=CASE u.telegram_user_id WHEN 10 THEN 'Админ' WHEN 12 THEN 'Имя Из чата' WHEN 13 THEN 'Игрок' END)
        FROM team_member m JOIN app_user u ON u.id=m.user_id`)
	check("SELECT NOT EXISTS(SELECT FROM app_user WHERE telegram_user_id=11) AND NOT EXISTS(SELECT FROM app_session)")
	event(5, 12, "member", "left")
	setup(6, group)
	api.group = func(id int64) (*tg.MessagesChatFull, error) {
		return groupPage(id, &tg.User{ID: 12, FirstName: "Вышел"}, &tg.User{ID: 13, FirstName: "Другое"}), nil
	}
	run(nil)
	check(`SELECT count(*)=3 AND bool_and(m.version=1 AND m.display_name='Игрок') FILTER (WHERE u.telegram_user_id=13)
        AND bool_and(NOT m.active) FILTER (WHERE u.telegram_user_id=12)
        FROM team_member m JOIN app_user u ON u.id=m.user_id`)
	event(7, 12, "left", "member")
	check(`SELECT active AND role='PLAYER' FROM team_member m JOIN app_user u ON u.id=m.user_id WHERE u.telegram_user_id=12`)
	// A join may be the only indication that a previous membership ended.
	if _, err := pool.Exec(ctx, `UPDATE team_member SET role='CAPTAIN',role_granted_at=verified_at
		WHERE user_id=(SELECT id FROM app_user WHERE telegram_user_id=13)`); err != nil {
		t.Fatal(err)
	}
	at += 10
	event(100, 13, "left", "administrator")
	check(`SELECT active AND role='PLAYER' AND display_name='Игрок'
		FROM team_member m JOIN app_user u ON u.id=m.user_id WHERE u.telegram_user_id=13`)

	setup(8, super)
	calls := 0
	api.channel = func(r *tg.ChannelsGetParticipantsRequest) (tg.ChannelsChannelParticipantsClass, error) {
		calls++
		if r.Channel.(*tg.InputChannel).ChannelID != 88 {
			t.Fatal("wrong channel")
		}
		if calls == 1 {
			return &tg.ChannelsChannelParticipants{Count: 5, Participants: []tg.ChannelParticipantClass{
				&tg.ChannelParticipantAdmin{UserID: 13}, &tg.ChannelParticipant{UserID: 42},
			}, Users: []tg.UserClass{&tg.User{ID: 13, FirstName: "Вторая"}, &tg.User{ID: 42, Bot: true}}}, nil
		}
		if calls != 2 || r.Offset != 2 {
			t.Fatalf("unexpected page %d, offset %d", calls, r.Offset)
		}
		return nil, errors.New("private RPC failure")
	}
	run(unavailable)
	check(`SELECT count(*)=2 AND count(DISTINCT m.user_id)=1 AND bool_and(m.role='PLAYER' AND m.active)
        FROM team_member m JOIN app_user u ON u.id=m.user_id WHERE u.telegram_user_id=13`)
	setup(9, super)
	api.channel = func(*tg.ChannelsGetParticipantsRequest) (tg.ChannelsChannelParticipantsClass, error) {
		return &tg.ChannelsChannelParticipants{}, nil
	}
	run(nil)
	check("SELECT count(*)=5 FROM team_member")

	setup(10, group)
	worker.bot.TestChatIDs = map[int64]bool{super: true}
	api.group = nil // disallowed queued request must not reach MTProto
	run(unavailable)
	worker.bot = bot
	setup(11, group)
	api.group = func(id int64) (*tg.MessagesChatFull, error) {
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { return teams.MigrateChat(ctx, tx, group, -1000000000077) }); err != nil {
			t.Fatal(err)
		}
		return groupPage(id, &tg.User{ID: 99, FirstName: "Чужой"}), nil
	}
	run(unavailable)
	check("SELECT NOT EXISTS (SELECT FROM app_user WHERE telegram_user_id=99)")
	setup(12, super)
	api.channel = func(*tg.ChannelsGetParticipantsRequest) (tg.ChannelsChannelParticipantsClass, error) {
		return nil, tgerr.New(420, "FLOOD_WAIT_120")
	}
	run(unavailable)
	setup(13, super)
	if worked, err := worker.process(ctx); worked || err != nil {
		t.Fatalf("ignored cooldown: %v %v", worked, err)
	}
	check("SELECT retry_at>now()+interval '100 seconds' FROM telegram_participant_limit WHERE bot_id=42")
}
