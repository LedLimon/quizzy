package app

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/LedLimon/quizzy/backend/internal/config"
	"github.com/LedLimon/quizzy/backend/internal/delivery"
	"github.com/LedLimon/quizzy/backend/internal/diagnostics"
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
	members := telegram.Membership{Token: cfg.TelegramBotToken, TestChatIDs: cfg.TestChatIDs, OnLookupFailure: diagnostics.LookupFailure(db)}
	client := telegram.Client{Membership: members, Username: cfg.TelegramBotUsername}
	var webhookURL string
	if cfg.TelegramUpdateMode == "webhook" {
		webhookURL = strings.TrimRight(cfg.PublicBaseURL, "/") + webhookPath
	}
	if err := client.Configure(ctx, webhookURL, cfg.TelegramWebhookSecret); err != nil {
		return nil, err
	}
	updates := telegram.Updates{
		Pool: db, Client: client, MiniAppURL: cfg.MiniAppURL(),
		Teams: teams.Connector{Pool: db, Telegram: client, Now: time.Now, DefaultTimeZone: cfg.DefaultTimeZone},
	}
	schedule := games.Service{
		Pool: db, Access: teams.Access{Now: time.Now},
		MiniAppURL: cfg.MiniAppURL(), PinFormat: telegram.PinFormat(cfg.PinFormat),
	}
	syncPins := telegram.PinSync{Client: client, Render: schedule.RenderPin}
	pins := delivery.Worker{Pool: db, Kind: "REFRESH_PIN", Prepare: syncPins.Prepare}
	notifications := delivery.NotificationSender{MiniAppURL: cfg.MiniAppURL(), Send: client.SendNotification, Offer: client.DeliverOffer}
	signals := notifications.Worker(db)
	ctx, cancel := context.WithCancel(ctx)
	var group sync.WaitGroup
	if cfg.TelegramAPIID != 0 && cfg.TelegramAPIHash != "" {
		updates.Teams.ImportBotID = client.BotID
		reader := telegram.NewParticipantWorker(db, client, cfg.TelegramAPIID, cfg.TelegramAPIHash)
		group.Go(func() { reader.Run(ctx) })
	}
	if cfg.TelegramUpdateMode == "webhook" {
		mux.HandleFunc("POST "+webhookPath, updates.Webhook(cfg.TelegramWebhookSecret))
	} else {
		group.Go(func() { updates.Poll(ctx) })
	}
	for range 2 {
		group.Go(func() { updates.Run(ctx) })
		group.Go(func() { runDelivery(ctx, pins) })
		group.Go(func() { runDelivery(ctx, signals) })
	}
	return func() {
		cancel()
		group.Wait()
	}, nil
}

// Retry a lost database connection without stopping either inbox worker.
func runDelivery(ctx context.Context, worker delivery.Worker) {
	for ctx.Err() == nil {
		if err := worker.Run(ctx); err != nil && ctx.Err() == nil {
			diagnostics.Failure("", "delivery", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}
