package telegram

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/gotd/td/tgerr"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/LedLimon/quizzy/backend/internal/teams"
)

type ParticipantWorker struct {
	pool    *pgxpool.Pool
	bot     Client
	connect participantSession
}

func NewParticipantWorker(pool *pgxpool.Pool, bot Client, apiID int, apiHash string) ParticipantWorker {
	return ParticipantWorker{pool: pool, bot: bot, connect: botSession(bot, apiID, apiHash)}
}

func (w ParticipantWorker) Run(ctx context.Context) {
	for ctx.Err() == nil {
		worked, err := w.process(ctx)
		if err != nil && ctx.Err() == nil {
			// RPC errors and the session may contain sensitive data.
			slog.Warn("Telegram participant import unavailable")
		}
		if worked && err == nil {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func (w ParticipantWorker) process(ctx context.Context) (bool, error) {
	// Limit a bot to one active reader, including across replicas. No
	// connection or database transaction is held during authorization or RPC.
	var p teams.ParticipantImport
	err := w.pool.QueryRow(ctx, `
		WITH job AS (
			SELECT team_id,bot_id FROM telegram_participant_import
			WHERE bot_id=$1 AND run_at<=now() AND NOT EXISTS (
				SELECT FROM telegram_participant_limit WHERE bot_id=$1 AND retry_at>now())
			ORDER BY run_at LIMIT 1 FOR UPDATE SKIP LOCKED
		), acquired AS (
			INSERT INTO telegram_participant_limit AS l(bot_id,request_id,retry_at)
			SELECT bot_id,gen_random_uuid(),now()+interval '1 minute' FROM job
			ON CONFLICT (bot_id) DO UPDATE SET request_id=excluded.request_id,
				retry_at=excluded.retry_at WHERE l.retry_at<=now()
			RETURNING bot_id,request_id,retry_at
		)
		UPDATE telegram_participant_import i SET request_id=a.request_id,run_at=a.retry_at
		FROM job j JOIN acquired a USING(bot_id)
		WHERE i.team_id=j.team_id
		RETURNING i.team_id,i.request_id,i.chat_id,i.origin,now()`, w.bot.BotID).
		Scan(&p.TeamID, &p.RequestID, &p.ChatID, &p.Origin, &p.Started)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}

	work, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	err = w.load(work, p)
	wait, limited := tgerr.AsFloodWait(err)
	if limited {
		wait = max(wait, time.Second)
	}
	// A later failure never undoes earlier pages. Ordinary refusals end
	// this attempt. FLOOD_WAIT postpones all work, including a new setup.
	_, finishErr := w.pool.Exec(ctx, `WITH cooldown AS (
		UPDATE telegram_participant_limit SET retry_at=clock_timestamp()+make_interval(secs=>$2)
		WHERE bot_id=$1 AND request_id=$3 RETURNING retry_at
	), retry AS (
		UPDATE telegram_participant_import SET run_at=c.retry_at FROM cooldown c
		WHERE request_id=$3 AND $4
	)
	DELETE FROM telegram_participant_import WHERE request_id=$3 AND NOT $4`,
		w.bot.BotID, wait.Seconds(), p.RequestID, limited)
	if finishErr != nil {
		return true, finishErr
	}
	if err != nil {
		return true, unavailable
	}
	return true, nil
}

func (w ParticipantWorker) load(ctx context.Context, p teams.ParticipantImport) error {
	if w.bot.TestChatIDs != nil && !w.bot.TestChatIDs[p.ChatID] {
		return unavailable
	}
	if err := p.Current(ctx, w.pool); err != nil {
		return err
	}
	return w.connect(ctx, func(ctx context.Context, api participantRPC) error {
		// Bound a partial snapshot even for an inconsistent count or a
		// server that returns the same nonempty page indefinitely.
		offset := 0
		for range 50 {
			if err := p.Current(ctx, w.pool); err != nil {
				return err
			}
			page, next, err := participants(ctx, api, p.ChatID, offset)
			if err != nil {
				return err
			}
			if len(page) > 0 {
				if err := p.Save(ctx, w.pool, page); err != nil {
					return err
				}
			}
			if next == 0 {
				return nil
			}
			offset = next
		}
		return nil
	})
}
