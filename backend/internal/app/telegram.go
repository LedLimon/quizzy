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
	"github.com/LedLimon/quizzy/backend/internal/teams"
	"github.com/LedLimon/quizzy/backend/internal/telegram"
)

const webhookPath = "/telegram/webhook"

// StartTelegram is called before serving HTTP. Stop both the long poll and
// inbox workers before closing the database, including on HTTP startup errors.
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
	ctx, cancel := context.WithCancel(ctx)
	var group sync.WaitGroup
	if cfg.TelegramUpdateMode == "webhook" {
		mux.HandleFunc("POST "+webhookPath, updates.Webhook(cfg.TelegramWebhookSecret))
	} else {
		group.Go(func() { updates.Poll(ctx) })
	}
	for range 2 {
		group.Go(func() { updates.Run(ctx) })
	}
	return func() {
		cancel()
		group.Wait()
	}, nil
}
