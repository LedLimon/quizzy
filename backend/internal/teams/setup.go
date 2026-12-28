package teams

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/LedLimon/quizzy/backend/internal/delivery"
)

var (
	ErrBotRights   = errors.New("bot needs administrator and pin rights")
	ErrAdminExists = errors.New("team already has an administrator")
)

type Team struct {
	ID, Name, PublicKey string
	ChatID              int64
}

type SetupInfo struct {
	Title, Name, Username string
}

type SetupChecker interface {
	MemberChecker
	// CheckSetup verifies the group, bot permissions and Telegram administrator.
	CheckSetup(ctx context.Context, chatID, actorID int64) (SetupInfo, error)
}

type Connector struct {
	Pool     *pgxpool.Pool
	Telegram SetupChecker
	Delivery delivery.Enqueuer
	Now      func() time.Time
}

// Setup takes Telegram IDs. The inbox uses the same two steps to commit the
// team, role, audit and pin request together with completion of the update.
func (c Connector) Setup(ctx context.Context, chatID, actorID int64) (Team, error) {
	plan, err := c.PrepareSetup(ctx, chatID, actorID)
	if err != nil {
		return Team{}, err
	}
	var team Team
	err = pgx.BeginFunc(ctx, c.Pool, func(tx pgx.Tx) error {
		team, err = plan.Apply(ctx, tx)
		return err
	})
	if err != nil {
		return Team{}, err
	}
	return team, nil
}

type SetupPlan struct {
	chatID, actorID int64
	info            SetupInfo
	checked         time.Time
	alreadyAdmin    bool
	departed        map[string]int64
	delivery        delivery.Enqueuer
}

type admin struct {
	ID                  string
	TelegramID, Version int64
}

const admins = `
	SELECT m.id, u.telegram_user_id, m.version FROM team_member m
	JOIN app_user u ON u.id = m.user_id JOIN team t ON t.id = m.team_id
	WHERE t.chat_id = $1 AND m.active AND m.role = 'ADMIN' ORDER BY m.id`

func (c Connector) PrepareSetup(ctx context.Context, chatID, actorID int64) (SetupPlan, error) {
	if chatID >= 0 || actorID <= 0 {
		return SetupPlan{}, ErrRoleRequired
	}
	rows, err := c.Pool.Query(ctx, admins, chatID)
	if err != nil {
		return SetupPlan{}, err
	}
	current, err := pgx.CollectRows(rows, pgx.RowToStructByPos[admin])
	if err != nil {
		return SetupPlan{}, err
	}
	checked := c.Now()
	info, err := c.Telegram.CheckSetup(ctx, chatID, actorID)
	if errors.Is(err, ErrBotRights) {
		// A direct check can also discover a missed my_chat_member event.
		_, saveErr := c.Pool.Exec(ctx, `
			UPDATE team SET bot_can_deliver = false, bot_checked_at = $2,
				bot_update_id = NULL, updated_at = now()
			WHERE chat_id = $1 AND (bot_checked_at IS NULL OR bot_checked_at < $2)`, chatID, checked)
		if saveErr != nil {
			return SetupPlan{}, saveErr
		}
	}
	if err != nil {
		return SetupPlan{}, err
	}
	p := SetupPlan{chatID: chatID, actorID: actorID, info: info, checked: checked,
		departed: make(map[string]int64), delivery: c.Delivery}
	for _, a := range current {
		if a.TelegramID == actorID {
			p.alreadyAdmin = true
			return p, nil
		}
	}
	// A missed departure must not lock the team forever. An app admin need
	// only be a member of the chat, not a Telegram administrator.
	for _, a := range current {
		present, err := c.Telegram.IsMember(ctx, chatID, a.TelegramID)
		if err != nil {
			return SetupPlan{}, ErrUnavailable
		}
		if present {
			return SetupPlan{}, ErrAdminExists
		}
		p.departed[a.ID] = a.Version
	}
	return p, nil
}

func (p SetupPlan) Apply(ctx context.Context, tx pgx.Tx) (Team, error) {
	// Serialize with migration and concurrent first setups even when there
	// is no team row yet. Never create a second team for a retired chat ID.
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", p.chatID); err != nil {
		return Team{}, err
	}
	var t Team
	var status string
	var lostRights bool
	err := tx.QueryRow(ctx, `
		SELECT id, chat_id, name, public_key, status,
			NOT bot_can_deliver AND coalesce(bot_checked_at > $2, false) FROM team
		WHERE chat_id = $1 OR migrated_from_chat_id = $1 FOR UPDATE`, p.chatID, p.checked).
		Scan(&t.ID, &t.ChatID, &t.Name, &t.PublicKey, &status, &lostRights)
	create := errors.Is(err, pgx.ErrNoRows)
	switch {
	case create:
		t.ChatID, t.Name, t.PublicKey = p.chatID, p.info.Title, uuid.NewString()
		err = tx.QueryRow(ctx, `
			INSERT INTO team(chat_id, name, public_key, schedule_revision, bot_checked_at)
			VALUES ($1, $2, $3, 1, $4) RETURNING id`, t.ChatID, t.Name, t.PublicKey, p.checked).Scan(&t.ID)
	case err != nil:
		return Team{}, err
	case t.ChatID != p.chatID || status != "ACTIVE":
		return Team{}, ErrNotFound
	case lostRights:
		return Team{}, ErrUnavailable
	default:
		_, err = tx.Exec(ctx, `UPDATE team SET bot_can_deliver = true, bot_checked_at = $2,
			bot_update_id = NULL, updated_at = now()
			WHERE id = $1 AND (bot_checked_at IS NULL OR bot_checked_at <= $2)`, t.ID, p.checked)
	}
	if err != nil {
		return Team{}, err
	}
	if !create {
		// Compare versions again under the team lock. In particular, a new
		// administrator or a returning member invalidates an earlier check.
		for id, version := range p.departed {
			if _, err := tx.Exec(ctx, deactivate, p.chatID, id, version, p.checked); err != nil {
				return Team{}, err
			}
		}
		var mine bool
		err = tx.QueryRow(ctx, `
			SELECT u.telegram_user_id = $2 FROM team_member m JOIN app_user u ON u.id = m.user_id
			WHERE m.team_id = $1 AND m.active AND m.role = 'ADMIN'
			ORDER BY (u.telegram_user_id = $2) DESC LIMIT 1 FOR UPDATE OF m`, t.ID, p.actorID).Scan(&mine)
		if err == nil {
			if !mine {
				return Team{}, ErrAdminExists
			}
			return t, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return Team{}, err
		}
		if p.alreadyAdmin {
			// A departure raced the checks. Never turn a replay into recovery.
			return Team{}, ErrUnavailable
		}
	}
	if err := p.grant(ctx, tx, t.ID, create); err != nil {
		return Team{}, err
	}
	return t, nil
}

func (p SetupPlan) grant(ctx context.Context, tx pgx.Tx, teamID string, create bool) error {
	var actor, member string
	err := tx.QueryRow(ctx, `
		INSERT INTO app_user(telegram_user_id, name, username) VALUES ($1,$2,nullif($3,''))
		ON CONFLICT (telegram_user_id) DO UPDATE SET name = excluded.name,
			username = excluded.username, version = app_user.version + 1, updated_at = now()
		RETURNING id`, p.actorID, p.info.Name, p.info.Username).Scan(&actor)
	if err != nil {
		return err
	}
	err = tx.QueryRow(ctx, `
		INSERT INTO team_member AS m(team_id, user_id, role, display_name, verified_at)
		VALUES ($1,$2,'ADMIN',$3,$4)
		ON CONFLICT (team_id, user_id) DO UPDATE SET active = true, role = 'ADMIN',
			verified_at = excluded.verified_at, version = m.version + 1, updated_at = now()
		RETURNING id`, teamID, actor, p.info.Name, p.checked).Scan(&member)
	if err != nil {
		return err
	}
	if create {
		return p.delivery.Enqueue(ctx, tx, delivery.Job{
			TeamID: teamID, Kind: "REFRESH_PIN", DedupeKey: "setup:" + teamID,
			Payload: []byte(`{"revision":1,"reason":"setup"}`),
		})
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO audit_log(team_id,actor_id,action,entity_type,entity_id,changes)
		VALUES ($1,$2,'ADMIN_RECOVERED','team_member',$3,'{"role":"ADMIN","active":true}')`,
		teamID, actor, member)
	return err
}

// MigrateChat accepts either half of Telegram's group -> supergroup event.
// A conflicting target is never merged with another team's data.
func MigrateChat(ctx context.Context, tx pgx.Tx, oldID, newID int64) error {
	if oldID >= 0 || newID >= 0 || oldID == newID {
		return ErrNotFound
	}
	for _, id := range []int64{min(oldID, newID), max(oldID, newID)} {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", id); err != nil {
			return err
		}
	}
	_, err := tx.Exec(ctx, `UPDATE team SET chat_id = $2, migrated_from_chat_id = $1,
		version = version + 1, updated_at = now() WHERE chat_id = $1 AND migrated_from_chat_id IS NULL`, oldID, newID)
	return err
}

// No role is restored on a join. As in CheckLink, returning users must
// establish a fresh membership via a verified interaction.
func Depart(ctx context.Context, tx pgx.Tx, chatID, userID, date int64) error {
	_, err := tx.Exec(ctx, `
		UPDATE team_member m SET active = false, role = 'PLAYER', version = m.version + 1,
			verified_at = to_timestamp($3), updated_at = now()
		FROM team t, app_user u WHERE t.id = m.team_id AND t.chat_id = $1
			AND u.id = m.user_id AND u.telegram_user_id = $2 AND m.active
			AND m.verified_at < to_timestamp($3) + interval '1 second'`, chatID, userID, date)
	return err
}

func BotRights(ctx context.Context, tx pgx.Tx, chatID, date, updateID int64, allowed bool) error {
	_, err := tx.Exec(ctx, `
		UPDATE team SET bot_can_deliver = $4, bot_checked_at = to_timestamp($2),
			bot_update_id = $3, updated_at = now() WHERE chat_id = $1 AND status = 'ACTIVE' AND
			(bot_checked_at IS NULL OR (date_trunc('second',bot_checked_at),coalesce(bot_update_id,-1))
				< (to_timestamp($2),$3))`, chatID, date, updateID, allowed)
	return err
}
