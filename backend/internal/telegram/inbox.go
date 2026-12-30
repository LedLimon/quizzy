package telegram

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/LedLimon/quizzy/backend/internal/diagnostics"
	"github.com/LedLimon/quizzy/backend/internal/teams"
)

type operation func(context.Context, pgx.Tx) error

// Network checks happen outside the transaction. Only the current lease
// holder can apply changes, in the same commit that marks the update done.
func (s Updates) prepare(ctx context.Context, id int64, kind string, e event) (operation, error) {
	switch kind {
	case "offer_review":
		return s.prepareOfferReview(ctx, e)
	case "start":
		return func(ctx context.Context, tx pgx.Tx) error {
			// Start can precede the first Mini App visit. It never grants membership.
			_, err := tx.Exec(ctx, `INSERT INTO app_user(telegram_user_id,name,can_dm)
				VALUES ($1,coalesce(nullif($2,''),'Игрок'),true)
				ON CONFLICT (telegram_user_id) DO UPDATE SET can_dm=true,
					version=app_user.version+1,updated_at=clock_timestamp()`, e.ChatID, e.FirstName)
			if err != nil {
				return err
			}
			_, err = tx.Exec(ctx, `INSERT INTO telegram_setup_hint(update_id,chat_id,recipient_id,reason)
				VALUES ($1,$2,$2,'START')`, id, e.ChatID)
			return err
		}, nil
	case "setup":
		allowed, known, err := manualSetup(ctx, s.Pool, e)
		if err != nil || !allowed {
			return nil, err
		}
		prepare := s.Teams.PrepareSetup
		if e.FirstOnly {
			prepare = s.Teams.PrepareFirstSetup
		}
		plan, err := prepare(ctx, e.ChatID, e.UserID)
		var moved *teams.ChatMigrated
		if errors.As(err, &moved) {
			e.ChatID = moved.NewID
			allowed, known, err = manualSetup(ctx, s.Pool, e)
			if err != nil || !allowed {
				return nil, err
			}
			plan, err = s.Teams.PrepareSetup(ctx, e.ChatID, e.UserID)
		}
		switch {
		case errors.Is(err, teams.ErrChatConflict), err == teams.ErrNotFound:
			return nil, nil
		case !known && (errors.Is(err, teams.ErrRoleRequired) || errors.Is(err, teams.ErrBotRights)):
			return nil, nil
		case errors.Is(err, teams.ErrRoleRequired):
			return queueSetupHint(id, e.ChatID, e.UserID, "ROLE_REQUIRED", "PENDING"), nil
		case errors.Is(err, teams.ErrBotCannotSend):
			return queueSetupHint(id, e.ChatID, e.UserID, "BOT_RIGHTS", "FAILED"), nil
		case errors.Is(err, teams.ErrBotRights):
			return queueSetupHint(id, e.ChatID, e.UserID, "BOT_RIGHTS", "PENDING"), nil
		case err != nil:
			return nil, err
		}
		return func(ctx context.Context, tx pgx.Tx) error {
			if err := teams.LockChat(ctx, tx, e.ChatID); err != nil {
				return err
			}
			ok, _, err := manualSetup(ctx, tx, e)
			if err != nil || !ok {
				return err
			}
			_, err = plan.Apply(ctx, tx)
			switch {
			case err == nil:
				return queueSetupHint(id, e.ChatID, e.UserID, "CONNECTED", "PENDING")(ctx, tx)
			case errors.Is(err, teams.ErrAdminExists):
				// A different Telegram administrator gets neither a grant nor a link.
				return nil
			case err == teams.ErrNotFound:
				return nil // disconnected team; a migration must retry the checks
			default:
				return err
			}
		}, nil
	case "migrate":
		return func(ctx context.Context, tx pgx.Tx) error {
			err := teams.MigrateChat(ctx, tx, e.ChatID, e.NewChatID)
			switch {
			case errors.Is(err, teams.ErrChatConflict):
				slog.Warn("alert", "operation", "migration", "code", "CHAT_CONFLICT", "requestId", uuid.NewString(), "update_id", id)
				return teams.BlockChatConflict(ctx, tx, e.ChatID, e.NewChatID)
			case errors.Is(err, teams.ErrNotFound):
				return nil // malformed pair, retrying cannot change the IDs
			default:
				return err
			}
		}, nil
	case "depart", "join":
		return func(ctx context.Context, tx pgx.Tx) error {
			if kind == "join" {
				return teams.MemberJoined(ctx, tx, e.ChatID, e.Date, id, teams.Participant{ID: e.UserID, Name: e.MemberName})
			}
			return teams.MembershipChange(ctx, tx, e.ChatID, e.UserID, e.Date, id, false)
		}, nil
	case "bot":
		return botChange(id, e), nil
	default:
		return nil, invalidUpdate
	}
}

// A new group requires the actual inviter. For an existing group, let the
// connector check for a vacant administration, without disclosing a link
// or diagnostic to an unrelated caller. Repeat under the grant lock.
func manualSetup(ctx context.Context, db interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, e event) (allowed, known bool, err error) {
	err = db.QueryRow(ctx, `WITH target AS (
		SELECT coalesce((SELECT new_chat_id FROM telegram_chat_migration WHERE old_chat_id=$1),$1) AS chat_id
	)
	SELECT EXISTS(SELECT FROM app_user WHERE telegram_user_id=$2 AND can_dm)
		AND (t.id IS NOT NULL OR (coalesce(b.inviter_id=$2,false) AND NOT EXISTS (
			SELECT FROM telegram_inbox i WHERE i.kind='bot' AND i.status<>'DONE'
			AND (i.payload->>'ChatID')::bigint=target.chat_id AND i.payload->>'ResetWelcome'='true'
			AND ((i.payload->>'Date')::bigint,i.update_id)>(b.membership_time,b.membership_update)))),
		t.id IS NULL OR EXISTS (SELECT FROM team_member m JOIN app_user u ON u.id=m.user_id
			WHERE m.team_id=t.id AND m.active AND m.role='ADMIN' AND u.telegram_user_id=$2)
	FROM target LEFT JOIN team t USING(chat_id) LEFT JOIN telegram_unbound_bot b USING(chat_id)`, e.ChatID, e.UserID).Scan(&allowed, &known)
	return
}

func (s Updates) ProcessOne(ctx context.Context) (bool, error) {
	var id int64
	var attempt int
	var kind string
	var e event
	var received time.Time
	err := s.Pool.QueryRow(ctx, `
		WITH candidate AS (
			SELECT update_id FROM telegram_inbox i
			WHERE ((status='PENDING' AND run_at<=now()) OR (status='PROCESSING' AND lease_until<=now()))
			  AND (kind IN ('callback','migrate') OR NOT EXISTS (
				SELECT FROM telegram_pending_migration
				WHERE (i.payload->>'ChatID')::bigint IN (old_chat_id,new_chat_id)
			  ))
			ORDER BY (kind='callback') DESC, (kind='migrate') DESC, update_id
			LIMIT 1 FOR UPDATE SKIP LOCKED
		)
		UPDATE telegram_inbox AS i SET status='PROCESSING', attempts=attempts+1,
			lease_until=now()+interval '1 minute'
		FROM candidate AS c WHERE i.update_id=c.update_id
		RETURNING i.update_id,i.attempts,i.kind,i.payload,i.created_at`).Scan(&id, &attempt, &kind, &e, &received)
	if errors.Is(err, pgx.ErrNoRows) {
		return s.sendSetupHint(ctx)
	}
	if err != nil {
		return false, err
	}

	work, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	var apply operation
	if kind == "callback" {
		err = s.processCallback(work, id, attempt, e, received)
	} else {
		apply, err = s.prepare(work, id, kind, e)
	}
	if err == nil {
		err = pgx.BeginFunc(work, s.Pool, func(tx pgx.Tx) error {
			tag, err := tx.Exec(work, `UPDATE telegram_inbox SET status='DONE', processed_at=now(),
				payload=NULL, lease_until=NULL WHERE update_id=$1 AND attempts=$2
				AND status='PROCESSING' AND lease_until>clock_timestamp()`, id, attempt)
			if err != nil || tag.RowsAffected() != 1 || apply == nil {
				return err
			}
			err = apply(work, tx)
			if kind == "setup" && errors.Is(err, teams.ErrChatConflict) {
				return nil // the binding was blocked while Telegram was being checked
			}
			return err
		})
	}
	if err != nil {
		delay := 1 << min(attempt-1, 8)
		var rejected *rejection
		if errors.As(err, &rejected) && rejected.code == 429 {
			delay = max(delay, rejected.retryAfter)
		}
		// A canceled worker can also leave the lease for the next process.
		_, retryErr := s.Pool.Exec(ctx, `UPDATE telegram_inbox SET status='PENDING',
			lease_until=NULL,run_at=now()+make_interval(secs=>$3)
			WHERE update_id=$1 AND attempts=$2 AND status='PROCESSING'`, id, attempt, delay)
		return true, errors.Join(err, retryErr)
	}
	if kind == "start" || kind == "setup" || kind == "bot" || kind == "callback" && isSetupButton(e.Data) {
		_, err = s.sendSetupHint(ctx)
	}
	return true, err
}

func (s Updates) Run(ctx context.Context) {
	for ctx.Err() == nil {
		worked, err := s.ProcessOne(ctx)
		if worked && err == nil {
			continue
		}
		wait := 200 * time.Millisecond
		if err != nil && ctx.Err() == nil {
			diagnostics.Failure("", "inbox", err)
			wait = time.Second
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}
