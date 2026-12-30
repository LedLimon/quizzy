package app

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/LedLimon/quizzy/backend/internal/diagnostics"
	"github.com/LedLimon/quizzy/backend/internal/games"
	"github.com/LedLimon/quizzy/backend/internal/teams"
)

// StartLifecycle owns only database work. A disabled or disconnected bot
// must not prevent a game from starting or moving into the archive.
func StartLifecycle(ctx context.Context, db *pgxpool.Pool, now func() time.Time) func() {
	service := games.Service{Pool: db, Access: teams.Access{Now: now}}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			if err := service.ProcessLifecycle(ctx); err != nil && ctx.Err() == nil {
				diagnostics.Failure("", "lifecycle", err)
			}
			if err := service.ProcessBookingChecks(ctx); err != nil && ctx.Err() == nil {
				operation := "booking"
				if errors.Is(err, games.ErrBookingCheck) {
					operation = "booking_check"
				}
				diagnostics.Failure("", operation, err)
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}
