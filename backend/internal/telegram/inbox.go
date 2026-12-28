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
	case "start":
		return func(ctx context.Context, tx pgx.Tx) error {
			// Start can precede the first Mini App visit. It never grants membership.
			_, err := tx.Exec(ctx, `INSERT INTO app_user(telegram_user_id,name,can_dm)
				VALUES ($1,coalesce(nullif($2,''),'Игрок'),true)
				ON CONFLICT (telegram_user_id) DO UPDATE SET can_dm=true,
					version=app_user.version+1,updated_at=clock_timestamp()`, e.ChatID, e.FirstName)
			return err
		}, nil
	case "setup":
		plan, err := s.Teams.PrepareSetup(ctx, e.ChatID, e.UserID)
		var moved *teams.ChatMigrated
		if errors.As(err, &moved) {
			e.ChatID = moved.NewID
			plan, err = s.Teams.PrepareSetup(ctx, e.ChatID, e.UserID)
		}
		switch {
		case errors.Is(err, teams.ErrChatConflict):
			return nil, nil
		case errors.Is(err, teams.ErrRoleRequired):
			return queueSetupHint(id, e.ChatID, "ROLE_REQUIRED", "PENDING"), nil
		case errors.Is(err, teams.ErrBotCannotSend):
			return queueSetupHint(id, e.ChatID, "BOT_RIGHTS", "FAILED"), nil
		case errors.Is(err, teams.ErrBotRights):
			return queueSetupHint(id, e.ChatID, "BOT_RIGHTS", "PENDING"), nil
		case errors.Is(err, teams.ErrAdminExists):
			return queueSetupHint(id, e.ChatID, "ADMIN_EXISTS", "PENDING"), nil
		case err != nil:
			return nil, err
		}
		return func(ctx context.Context, tx pgx.Tx) error {
			// A competing setup may win after the check. Roll back this plan's
			// changes to the savepoint and commit only the rejection.
			err := pgx.BeginFunc(ctx, tx, func(sub pgx.Tx) error {
				_, err := plan.Apply(ctx, sub)
				return err
			})
			if errors.Is(err, teams.ErrAdminExists) {
				return queueSetupHint(id, e.ChatID, "ADMIN_EXISTS", "PENDING")(ctx, tx)
			}
			if err == teams.ErrNotFound {
				return nil // disconnected team; a migration must retry the checks
			}
			return err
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
			return teams.MembershipChange(ctx, tx, e.ChatID, e.UserID, e.Date, id, kind == "join")
		}, nil
	case "bot":
		return func(ctx context.Context, tx pgx.Tx) error {
			// Older persisted events only have Allowed (send and pin).
			canSend := e.Allowed || e.CanSend
			if !canSend {
				if err := cancelUnboundHints(ctx, tx, e.ChatID); err != nil {
					return err
				}
			}
			return teams.BotPermissions(ctx, tx, e.ChatID, e.Date, id, e.Allowed, canSend)
		}, nil
	default:
		return nil, invalidUpdate
	}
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
	if kind == "setup" {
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
