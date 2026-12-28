package teams

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/LedLimon/quizzy/backend/internal/delivery"
)

var (
	ErrBotRights     = errors.New("bot needs administrator and pin rights")
	ErrBotCannotSend = fmt.Errorf("bot cannot send a setup reply: %w", ErrBotRights)
	ErrAdminExists   = errors.New("team already has an administrator")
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
	Pool            *pgxpool.Pool
	Telegram        SetupChecker
	Delivery        delivery.Enqueuer
	Now             func() time.Time
	DefaultTimeZone *time.Location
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
	origin          int64
	info            SetupInfo
	checked         time.Time
	alreadyAdmin    bool
	departed        map[string]int64
	delivery        delivery.Enqueuer
	timeZone        string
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
	origin, err := chatOrigin(ctx, c.Pool, chatID)
	if err != nil {
		return SetupPlan{}, err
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
			UPDATE team SET bot_can_deliver = false, bot_can_send = $3, bot_checked_at = $2,
				bot_update_id = CASE WHEN bot_checked_at = $2 THEN bot_update_id END, updated_at = now()
			WHERE chat_id = $1 AND status = 'ACTIVE' AND (bot_checked_at IS NULL OR bot_checked_at < $2
				OR (bot_checked_at = $2 AND (bot_can_deliver OR NOT $3)))`,
			chatID, checked, !errors.Is(err, ErrBotCannotSend))
		if saveErr != nil {
			return SetupPlan{}, saveErr
		}
	}
	if err != nil {
		return SetupPlan{}, err
	}
	p := SetupPlan{chatID: chatID, actorID: actorID, origin: origin, info: info, checked: checked,
		departed: make(map[string]int64), delivery: c.Delivery, timeZone: "Europe/Moscow"}
	if c.DefaultTimeZone != nil {
		p.timeZone = c.DefaultTimeZone.String()
	}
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
	if err := p.lockChat(ctx, tx); err != nil {
		return Team{}, err
	}
	var t Team
	var status string
	var lostRights bool
	err := tx.QueryRow(ctx, `
		SELECT id, chat_id, name, public_key, status,
			NOT bot_can_deliver AND coalesce(bot_checked_at >= $2, false) FROM team
		WHERE chat_id = $1 FOR UPDATE`, p.chatID, p.checked).
		Scan(&t.ID, &t.ChatID, &t.Name, &t.PublicKey, &status, &lostRights)
	create := errors.Is(err, pgx.ErrNoRows)
	switch {
	case create:
		t.ChatID, t.Name, t.PublicKey = p.chatID, p.info.Title, uuid.NewString()
		err = tx.QueryRow(ctx, `
			INSERT INTO team(chat_id, name, public_key, schedule_revision, bot_checked_at, time_zone, migrated_from_chat_id)
			VALUES ($1, $2, $3, 1, $4, $5, (SELECT old_chat_id FROM telegram_chat_migration WHERE new_chat_id=$1))
			RETURNING id`, t.ChatID, t.Name, t.PublicKey, p.checked, p.timeZone).Scan(&t.ID)
	case err != nil:
		return Team{}, err
	case status != "ACTIVE":
		return Team{}, ErrNotFound
	case lostRights:
		return Team{}, ErrUnavailable
	default:
		_, err = tx.Exec(ctx, `UPDATE team SET bot_can_deliver = true, bot_can_send = true, bot_checked_at = $2,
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
		INSERT INTO team_member AS m(team_id, user_id, role, display_name, verified_at, joined_at, role_granted_at)
		VALUES ($1,$2,'ADMIN',$3,$4,$4,$4)
		ON CONFLICT (team_id, user_id) DO UPDATE SET active = true, role = 'ADMIN',
			verified_at = greatest(m.verified_at, excluded.verified_at),
			joined_at = CASE WHEN m.active THEN m.joined_at ELSE excluded.joined_at END,
			role_granted_at = excluded.role_granted_at, version = m.version + 1, updated_at = now()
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

func Depart(ctx context.Context, tx pgx.Tx, chatID, userID, date int64) error {
	return MembershipChange(ctx, tx, chatID, userID, date, 0, false)
}

// A transition from absent to present also proves an earlier departure, even
// if the corresponding "left" update arrives later. A chat event never grants
// access. Keep only a login or presence check that already saw the return.
func MembershipChange(ctx context.Context, tx pgx.Tx, chatID, userID, date, updateID int64, joined bool) error {
	at := time.Unix(date, 0)
	// Advance the cursor even when the new login or grant is already known.
	// Otherwise a lower update_id in that same second could still undo it.
	var memberID string
	err := tx.QueryRow(ctx, `
		UPDATE team_member m SET member_event_at = $3, member_update_id = $4
		FROM team t, app_user u WHERE t.id = m.team_id AND (t.chat_id = $1 OR t.migrated_from_chat_id = $1)
			AND u.id = m.user_id AND u.telegram_user_id = $2
			AND (m.member_event_at IS NULL OR (m.member_event_at, m.member_update_id) < ($3, $4))
		RETURNING m.id`, chatID, userID, at, updateID).Scan(&memberID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	cutoff := at
	if !joined {
		// Telegram timestamps have second precision. A departure wins an
		// ambiguous tie with a local check. Order Telegram ties by update_id.
		cutoff = at.Add(time.Second)
	}
	_, err = tx.Exec(ctx, `
		UPDATE team_member SET active = active AND verified_at >= $2,
			joined_at = CASE WHEN active AND verified_at >= $2 THEN verified_at END,
			role = 'PLAYER', role_granted_at = NULL, version = version + 1, updated_at = now()
		WHERE id = $1 AND (joined_at IS NULL OR joined_at < $2)
			AND (role_granted_at IS NULL OR role_granted_at < $2)`, memberID, cutoff)
	return err
}

func BotRights(ctx context.Context, tx pgx.Tx, chatID, date, updateID int64, allowed bool) error {
	return BotPermissions(ctx, tx, chatID, date, updateID, allowed, allowed)
}

func BotPermissions(ctx context.Context, tx pgx.Tx, chatID, date, updateID int64, canDeliver, canSend bool) error {
	_, err := tx.Exec(ctx, `
		UPDATE team SET bot_can_deliver = $4, bot_can_send = $5, bot_checked_at = to_timestamp($2),
			bot_update_id = $3, updated_at = now() WHERE chat_id = $1 AND status = 'ACTIVE' AND
			(bot_checked_at IS NULL OR (date_trunc('second',bot_checked_at),coalesce(bot_update_id,-1))
				< (to_timestamp($2),$3))`, chatID, date, updateID, canDeliver, canSend)
	return err
}
