package teams

import (
	"context"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Participant is deliberately independent of Telegram's full user profile.
type Participant struct {
	ID   int64
	Name string
}

// The chat lock orders these events with page commits. A late join cannot
// overtake a departure, even when both occurred in the same second.
func recordDeparture(ctx context.Context, tx pgx.Tx, chatID, userID, date, updateID int64) error {
	_, err := tx.Exec(ctx, `INSERT INTO telegram_member_departure AS d VALUES ($1,$2,$3,$4)
		ON CONFLICT (chat_id,telegram_user_id) DO UPDATE SET event_time=$3,update_id=$4
		WHERE (d.event_time,d.update_id)<($3,$4)`, chatID, userID, date, updateID)
	return err
}

func discoverJoin(ctx context.Context, tx pgx.Tx, chatID, userID, date, updateID int64, name string) error {
	if _, err := tx.Exec(ctx, `DELETE FROM telegram_member_departure WHERE chat_id=$1 AND telegram_user_id=$2
		AND (event_time,update_id)<($3,$4)`, chatID, userID, date, updateID); err != nil {
		return err
	}
	if name == "" {
		return nil
	}
	var teamID string
	err := tx.QueryRow(ctx, `SELECT id FROM team WHERE chat_id=$1 AND status='ACTIVE' FOR SHARE`, chatID).Scan(&teamID)
	if err == pgx.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	at := time.Unix(date, 0)
	if err := discover(ctx, tx, teamID, at, []Participant{{ID: userID, Name: name}}); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE team_member m SET member_event_at=$3,member_update_id=$4,member_event_joined=true,verified_at=$3
		FROM app_user u WHERE m.user_id=u.id AND m.team_id=$1 AND u.telegram_user_id=$2
		AND m.discovered AND m.member_event_at IS NULL`, teamID, userID, at, updateID)
	return err
}

type ParticipantImport struct {
	TeamID, RequestID string
	ChatID, Origin    int64
	Started           time.Time
}

// Check the binding before each RPC and again under the chat lock at
// commit. A migration may replace a temporary team at the destination.
func (p ParticipantImport) Current(ctx context.Context, db interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}) error {
	origin, err := chatOrigin(ctx, db, p.ChatID)
	if err != nil {
		return err
	}
	if origin != p.Origin {
		return ErrNotFound
	}
	var ok bool
	// In Save, keep disconnect and lease replacement from racing the inserts.
	err = db.QueryRow(ctx, `SELECT true FROM team t
		JOIN telegram_participant_import i ON i.team_id=t.id AND i.chat_id=t.chat_id
		WHERE t.id=$1 AND t.chat_id=$2 AND i.request_id=$3 AND t.status='ACTIVE' AND t.bot_can_deliver
		FOR SHARE OF t,i`,
		p.TeamID, p.ChatID, p.RequestID).Scan(&ok)
	return lookupError(err)
}

func (p ParticipantImport) Save(ctx context.Context, db *pgxpool.Pool, page []Participant) error {
	return pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", p.ChatID); err != nil {
			return err
		}
		if err := p.Current(ctx, tx); err != nil {
			return err
		}
		return discover(ctx, tx, p.TeamID, p.Started, page)
	})
}

// A snapshot is additive only. Neither omission nor presence can change
// existing roles, display names, verification times or inactive memberships.
func discover(ctx context.Context, tx pgx.Tx, teamID string, at time.Time, page []Participant) error {
	var ids []int64
	var names []string
	for _, u := range page {
		name := strings.TrimSpace(u.Name)
		if u.ID > 0 && name != "" && !strings.ContainsRune(name, 0) {
			ids = append(ids, u.ID)
			names = append(names, name)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	const candidates = ` FROM unnest($2::bigint[], $3::text[]) AS p(id,name)
		WHERE NOT EXISTS (SELECT FROM telegram_member_departure d
			JOIN team t ON t.chat_id=d.chat_id WHERE t.id=$1 AND d.telegram_user_id=p.id)`
	// Separate statements also see a concurrent first login after waiting
	// on app_user's unique key. Acquire those keys in deterministic order.
	if _, err := tx.Exec(ctx, `INSERT INTO app_user(telegram_user_id,name)
		SELECT p.id,p.name`+candidates+` ORDER BY p.id ON CONFLICT DO NOTHING`, teamID, ids, names); err != nil {
		return err
	}
	// A listing may predate a delayed leave. Only a live check or a named
	// join can establish verified presence after that break.
	_, err := tx.Exec(ctx, `INSERT INTO team_member(team_id,user_id,display_name,verified_at,joined_at,discovered)
		SELECT $1,u.id,p.name,'epoch',$4,true FROM (SELECT *`+candidates+`) p
		JOIN app_user u ON u.telegram_user_id=p.id
		ON CONFLICT (team_id,user_id) DO NOTHING`, teamID, ids, names, at)
	return err
}
