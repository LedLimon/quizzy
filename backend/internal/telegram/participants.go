package telegram

import (
	"context"
	"strings"

	"github.com/gotd/td/session"
	mt "github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"

	"github.com/LedLimon/quizzy/backend/internal/teams"
)

// This client can only read participants. The existing Bot API webhook or
// poller remains the single update consumer.
type participantRPC interface {
	MessagesGetFullChat(context.Context, int64) (*tg.MessagesChatFull, error)
	ChannelsGetParticipants(context.Context, *tg.ChannelsGetParticipantsRequest) (tg.ChannelsChannelParticipantsClass, error)
}

type participantSession func(context.Context, func(context.Context, participantRPC) error) error

func botSession(bot Client, apiID int, apiHash string) participantSession {
	// Scope the session to this process and this verified bot. Never load a
	// file from another deployment or log the library's RPC diagnostics.
	storage := &session.StorageMemory{}
	return func(ctx context.Context, read func(context.Context, participantRPC) error) error {
		client := mt.NewClient(apiID, apiHash, mt.Options{NoUpdates: true, SessionStorage: storage})
		return client.Run(ctx, func(ctx context.Context) error {
			status, err := client.Auth().Status(ctx)
			if err != nil {
				return err
			}
			me := status.User
			if !status.Authorized {
				auth, err := client.Auth().Bot(ctx, bot.Token)
				if err != nil {
					return err
				}
				me, _ = auth.User.(*tg.User)
			}
			if me == nil || !me.Bot || me.ID != bot.BotID {
				return unavailable
			}
			return read(ctx, client.API())
		})
	}
}

// https://core.telegram.org/api/bots/ids — basic groups and supergroups
// have distinct Bot API ID ranges. Never reinterpret another peer type.
const channelBase int64 = 1_000_000_000_000

func participants(ctx context.Context, api participantRPC, chatID int64, offset int) (page []teams.Participant, next int, err error) {
	ids := make(map[int64]bool)
	var users []tg.UserClass
	switch {
	case chatID < 0 && chatID > -channelBase:
		full, err := api.MessagesGetFullChat(ctx, -chatID)
		if err != nil {
			return nil, 0, err
		}
		group, ok := full.FullChat.(*tg.ChatFull)
		if !ok || group.ID != -chatID {
			return nil, 0, unavailable
		}
		list, ok := group.Participants.(*tg.ChatParticipants)
		if !ok || list.ChatID != group.ID {
			return nil, 0, unavailable
		}
		for _, p := range list.Participants {
			ids[p.GetUserID()] = true
		}
		users = full.Users
	case chatID < -channelBase && chatID >= -1_997_852_516_352:
		// Bots use a zero access hash without a local peer cache.
		// https://core.telegram.org/api/peers#access-hash
		result, err := api.ChannelsGetParticipants(ctx, &tg.ChannelsGetParticipantsRequest{
			Channel: &tg.InputChannel{ChannelID: -chatID - channelBase},
			Filter:  &tg.ChannelParticipantsRecent{}, Offset: offset, Limit: 200,
		})
		if err != nil {
			return nil, 0, err
		}
		list, ok := result.(*tg.ChannelsChannelParticipants)
		if !ok {
			return nil, 0, unavailable
		}
		for _, item := range list.Participants {
			switch p := item.(type) {
			case *tg.ChannelParticipant:
				ids[p.UserID] = true
			case *tg.ChannelParticipantAdmin:
				ids[p.UserID] = true
			case *tg.ChannelParticipantCreator:
				ids[p.UserID] = true
			case *tg.ChannelParticipantBanned:
				// A restricted user may still be in the group.
				if u, ok := p.Peer.(*tg.PeerUser); ok && !p.Left && !p.BannedRights.ViewMessages {
					ids[u.UserID] = true
				}
			}
		}
		users = list.Users
		// Count raw participants, including filtered entries and duplicates.
		if n := len(list.Participants); n > 0 && offset+n < list.Count {
			next = offset + n
		}
	default:
		return nil, 0, unavailable
	}
	// users also contains inviters and other references outside the list.
	for _, item := range users {
		u, ok := item.(*tg.User)
		if !ok || !ids[u.ID] || u.Bot || u.Deleted || u.Self || u.ID <= 0 {
			continue
		}
		name := strings.TrimSpace(u.FirstName + " " + u.LastName)
		if name != "" {
			page = append(page, teams.Participant{ID: u.ID, Name: name})
			delete(ids, u.ID)
		}
	}
	return page, next, nil
}
