package app

import (
	"context"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/LedLimon/quizzy/backend/internal/api"
	"github.com/LedLimon/quizzy/backend/internal/config"
	"github.com/LedLimon/quizzy/backend/internal/diagnostics"
	"github.com/LedLimon/quizzy/backend/internal/games"
	"github.com/LedLimon/quizzy/backend/internal/identity"
	"github.com/LedLimon/quizzy/backend/internal/teams"
	"github.com/LedLimon/quizzy/backend/internal/telegram"
)

func New(db *pgxpool.Pool, cfg config.Config, now func() time.Time) *http.ServeMux {
	mux := http.NewServeMux()
	botToken := cfg.TelegramBotToken
	members := telegram.Membership{Token: botToken, TestChatIDs: cfg.TestChatIDs, OnLookupFailure: diagnostics.LookupFailure(db)}
	access := teams.Access{Pool: db, Members: members, Now: now}
	sessions := identity.Sessions{Pool: db, Teams: access, BotToken: botToken, Now: now}
	api.RegisterAuth(mux, sessions)
	gameService := games.Service{Pool: db, Access: access, PinFormat: telegram.PinFormat(cfg.PinFormat), MiniAppURL: cfg.MiniAppURL()}
	api.RegisterTeamManagement(mux, sessions, gameService)
	api.RegisterGames(mux, sessions, gameService)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		w.Header().Set("Date", now().UTC().Format(http.TimeFormat))
		w.Header().Set("Cache-Control", "no-store")
		if err := db.Ping(ctx); err != nil {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Write([]byte("ok\n"))
	})
	return mux
}
