package app

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/LedLimon/quizzy/backend/internal/config"
	"github.com/LedLimon/quizzy/backend/internal/delivery"
	"github.com/LedLimon/quizzy/backend/internal/games"
	"github.com/LedLimon/quizzy/backend/internal/teams"
	"github.com/LedLimon/quizzy/backend/internal/telegram"
)

const webhookPath = "/telegram/webhook"

// StartTelegram is called before serving HTTP. Stop all workers before
// closing the database, including on HTTP startup errors.
func StartTelegram(ctx context.Context, mux *http.ServeMux, db *pgxpool.Pool, cfg config.Config) (stop func(), err error) {
	if !cfg.ExternalDeliveryEnabled {
		return func() {}, nil
	}
	client := telegram.Client{Membership: telegram.Membership{Token: cfg.TelegramBotToken}, Username: cfg.TelegramBotUsername}
	var webhookURL string
	if cfg.TelegramUpdateMode == "webhook" {
		webhookURL = strings.TrimRight(cfg.PublicBaseURL, "/") + webhookPath
	}
	if err := client.Configure(ctx, webhookURL, cfg.TelegramWebhookSecret); err != nil {
		return nil, err
	}
	updates := telegram.Updates{
		Pool: db, Client: client,
		Teams: teams.Connector{Pool: db, Telegram: client, Delivery: delivery.Queue{}, Now: time.Now, DefaultTimeZone: cfg.DefaultTimeZone},
	}
	schedule := games.Service{
		Pool: db, Access: teams.Access{Now: time.Now},
		MiniAppURL: cfg.MiniAppURL(), PinFormat: telegram.PinFormat(cfg.PinFormat),
	}
	syncPins := telegram.PinSync{Client: client, Render: schedule.RenderPin}
	pins := delivery.Worker{Pool: db, Kind: "REFRESH_PIN", Prepare: syncPins.Prepare}
	ctx, cancel := context.WithCancel(ctx)
	var group sync.WaitGroup
	if cfg.TelegramUpdateMode == "webhook" {
		mux.HandleFunc("POST "+webhookPath, updates.Webhook(cfg.TelegramWebhookSecret))
	} else {
		group.Go(func() { updates.Poll(ctx) })
	}
	for range 2 {
		group.Go(func() { updates.Run(ctx) })
		group.Go(func() { runPins(ctx, pins) })
	}
	return func() {
		cancel()
		group.Wait()
	}, nil
}

// Retry a lost database connection without stopping either inbox worker.
func runPins(ctx context.Context, pins delivery.Worker) {
	for ctx.Err() == nil {
		if err := pins.Run(ctx); err != nil && ctx.Err() == nil {
			slog.Warn("telegram pin processing failed")
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}
