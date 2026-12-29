package teams

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	ErrBotRights     = errors.New("bot needs administrator and send rights")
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
	// ImportBotID is set only for a verified bot with MTProto enabled.
	ImportBotID     int64
	Pool            *pgxpool.Pool
	Telegram        SetupChecker
	Now             func() time.Time
	DefaultTimeZone *time.Location
}

// Setup takes Telegram IDs. The inbox uses the same two steps to commit the
// team, role, audit and reply together with completion of the update.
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
	importBotID     int64
	chatID, actorID int64
	origin          int64
	firstOnly       bool
	botUpdate       *int64
	info            SetupInfo
	checked         time.Time
	candidate       setupCandidate
	replay          bool
	timeZone        string
}

type memberRef struct {
	ID                  string
	TelegramID, Version int64
}

const admins = `
	SELECT m.id, u.telegram_user_id, m.version FROM team_member m
	JOIN app_user u ON u.id = m.user_id JOIN team t ON t.id = m.team_id
	WHERE t.chat_id = $1 AND m.active AND m.role = 'ADMIN' ORDER BY m.id`

func (c Connector) PrepareSetup(ctx context.Context, chatID, actorID int64) (SetupPlan, error) {
	return c.prepareSetup(ctx, chatID, actorID, false)
}

// PrepareFirstSetup uses the same Telegram and membership checks as /setup,
// but a button cannot inspect, revoke or recover an existing team's roles.
func (c Connector) PrepareFirstSetup(ctx context.Context, chatID, actorID int64) (SetupPlan, error) {
	return c.prepareSetup(ctx, chatID, actorID, true)
}

func (c Connector) prepareSetup(ctx context.Context, chatID, actorID int64, firstOnly bool) (SetupPlan, error) {
	if chatID >= 0 || actorID <= 0 {
		return SetupPlan{}, ErrRoleRequired
	}
	origin, err := chatOrigin(ctx, c.Pool, chatID)
	if err != nil {
		return SetupPlan{}, err
	}
	var current []memberRef
	var botUpdate *int64
	if firstOnly {
		// A promotion may be visible to getChatMember before its update
		// reaches the inbox. Remember which observation predates the check.
		err = c.Pool.QueryRow(ctx, `SELECT (SELECT update_id FROM telegram_unbound_bot WHERE chat_id=$1)
			WHERE NOT EXISTS (SELECT FROM team WHERE chat_id=$1)`, chatID).Scan(&botUpdate)
		if errors.Is(err, pgx.ErrNoRows) {
			return SetupPlan{}, ErrNotFound
		}
		if err != nil {
			return SetupPlan{}, err
		}
	} else {
		rows, err := c.Pool.Query(ctx, admins, chatID)
		if err != nil {
			return SetupPlan{}, err
		}
		current, err = pgx.CollectRows(rows, pgx.RowToStructByPos[memberRef])
		if err != nil {
			return SetupPlan{}, err
		}
	}
	candidate, err := readCandidate(ctx, c.Pool, chatID, actorID)
	if err != nil {
		return SetupPlan{}, err
	}
	checked := c.Now()
	info, err := c.Telegram.CheckSetup(ctx, chatID, actorID)
	if !firstOnly && errors.Is(err, ErrBotRights) {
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
	p := SetupPlan{chatID: chatID, actorID: actorID, origin: origin, importBotID: c.ImportBotID,
		firstOnly: firstOnly, botUpdate: botUpdate,
		info: info, checked: checked, candidate: candidate,
		timeZone: "Europe/Moscow"}
	if c.DefaultTimeZone != nil {
		p.timeZone = c.DefaultTimeZone.String()
	}
	for _, a := range current {
		if a.TelegramID == actorID {
			p.replay = true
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
			// A repeat can restore the bot's permissions and return the link,
			// but it must never become a grant if this admin leaves.
			p.replay = true
			return p, nil
		}
		// A confirmed absence stands on its own, even if a different
		// administrator is present, the lease expires or the candidate
		// leaves before Apply. Commit it with the same version and chat
		// checks used by RequireAccess, outside the grant transaction.
		if err := membershipTransaction(ctx, c.Pool, func(tx pgx.Tx) error {
			return deactivateMember(ctx, tx, chatID, a.ID, a.Version, checked, true)
		}); err != nil {
			return SetupPlan{}, err
		}
	}
	return p, nil
}

func (p SetupPlan) Apply(ctx context.Context, tx pgx.Tx) (Team, error) {
	t, err := p.bind(ctx, tx)
	if err != nil || p.importBotID == 0 {
		return t, err
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO telegram_participant_import(team_id,bot_id,chat_id,origin) VALUES ($1,$2,$3,$4)
		ON CONFLICT (team_id) DO UPDATE SET request_id=excluded.request_id,bot_id=excluded.bot_id,
			chat_id=excluded.chat_id,origin=excluded.origin,run_at=excluded.run_at`,
		t.ID, p.importBotID, t.ChatID, p.origin)
	return t, err
}

func (p SetupPlan) bind(ctx context.Context, tx pgx.Tx) (Team, error) {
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
		// A demotion can arrive after getChatMember but before a team
		// exists. The chat lock also serializes us with BotPermissions.
		err = tx.QueryRow(ctx, `
			INSERT INTO team(chat_id, name, public_key, bot_checked_at, time_zone, migrated_from_chat_id)
			SELECT $1, $2, $3, $4, $5, (SELECT old_chat_id FROM telegram_chat_migration WHERE new_chat_id=$1)
			WHERE NOT EXISTS (SELECT FROM telegram_unbound_bot WHERE chat_id=$1 AND NOT can_deliver
				AND update_id IS DISTINCT FROM $6::bigint
				AND ($6 IS NOT NULL OR to_timestamp(event_time) >= date_trunc('second', $4::timestamptz)))
			RETURNING id`, t.ChatID, t.Name, t.PublicKey, p.checked, p.timeZone, p.botUpdate).Scan(&t.ID)
		if errors.Is(err, pgx.ErrNoRows) {
			if p.firstOnly {
				return Team{}, ErrBotRights
			}
			return Team{}, ErrUnavailable
		}
	case err != nil:
		return Team{}, err
	case p.firstOnly || status != "ACTIVE":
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
		// A new administrator may have been appointed during the checks.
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
		if p.replay {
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
	// Match the login lock order (app_user first). Before the first login
	// there is no member row to lock, so compare the chat revision instead.
	if p.candidate.memberID == nil {
		revision, err := advanceUnbound(ctx, tx, p.chatID)
		if err != nil {
			return err
		}
		if revision != p.candidate.version+1 {
			return ErrUnavailable
		}
	}
	err = tx.QueryRow(ctx, `
		INSERT INTO team_member AS m(team_id, user_id, role, display_name, verified_at, joined_at, role_granted_at)
		SELECT $1,$2,'ADMIN',$3,$4,$4,$4
		WHERE $5::uuid IS NULL OR EXISTS (SELECT FROM team_member WHERE id = $5 AND team_id = $1 AND user_id = $2)
		ON CONFLICT (team_id, user_id) DO UPDATE SET active = true, role = 'ADMIN', discovered = false,
			verified_at = greatest(m.verified_at, excluded.verified_at),
			joined_at = CASE WHEN m.active THEN m.joined_at ELSE excluded.joined_at END,
			revoked_version = CASE WHEN m.active THEN m.revoked_version ELSE m.version + 1 END,
			role_granted_at = excluded.role_granted_at, version = m.version + 1, updated_at = now()
		WHERE m.id = $5 AND m.version = $6
		RETURNING id`, teamID, actor, p.info.Name, p.checked, p.candidate.memberID, p.candidate.version).Scan(&member)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrUnavailable
	}
	if err != nil {
		return err
	}
	if create {
		return nil
	}
	// A vacancy can outlive the last administrator. Give the recovered
	// admin the open work that could not be routed at departure.
	if _, err = tx.Exec(ctx, `
		UPDATE captain_task c SET assignee_id=$2,version=c.version+1,updated_at=clock_timestamp()
		FROM game g WHERE c.team_id=$1 AND c.game_id=g.id AND g.team_id=c.team_id
			AND c.status='OPEN' AND c.assignee_id IS NULL AND g.captain_id IS NULL
			AND g.status='PUBLISHED' AND g.roster_frozen_at IS NULL AND g.starts_at>clock_timestamp()`, teamID, member); err != nil {
		return err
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

func BotRights(ctx context.Context, tx pgx.Tx, chatID, date, updateID int64, allowed bool) error {
	return BotPermissions(ctx, tx, chatID, date, updateID, allowed, allowed)
}

func BotPermissions(ctx context.Context, tx pgx.Tx, chatID, date, updateID int64, canDeliver, canSend bool) error {
	// A bot event may precede the migration, even when the new chat
	// temporarily has its own /setup row. Preserve the latest observation.
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", chatID); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `
		INSERT INTO telegram_unbound_bot AS b(chat_id,event_time,update_id,can_deliver,can_send)
		SELECT $1,$2,$3,$4,$5 WHERE NOT EXISTS (
			SELECT FROM telegram_chat_migration WHERE $1=old_chat_id OR
				($1=new_chat_id AND EXISTS (SELECT FROM team WHERE chat_id=$1)))
		ON CONFLICT (chat_id) DO UPDATE SET event_time=excluded.event_time, update_id=excluded.update_id,
			can_deliver=excluded.can_deliver, can_send=excluded.can_send
		WHERE (b.event_time,b.update_id) < (excluded.event_time,excluded.update_id)`,
		chatID, date, updateID, canDeliver, canSend)
	if err != nil {
		return err
	}
	return updateBotPermissions(ctx, tx, chatID, date, updateID, canDeliver, canSend)
}

func updateBotPermissions(ctx context.Context, tx pgx.Tx, chatID, date, updateID int64, canDeliver, canSend bool) error {
	_, err := tx.Exec(ctx, `
		UPDATE team SET bot_can_deliver = $4, bot_can_send = $5, bot_checked_at = to_timestamp($2),
			bot_update_id = $3, updated_at = now() WHERE chat_id = $1 AND status = 'ACTIVE' AND
			(bot_checked_at IS NULL OR (date_trunc('second',bot_checked_at),coalesce(bot_update_id,-1))
				< (to_timestamp($2),$3))`, chatID, date, updateID, canDeliver, canSend)
	return err
}
