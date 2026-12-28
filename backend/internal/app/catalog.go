package app

import (
	"context"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/LedLimon/quizzy/backend/internal/catalog"
	"github.com/LedLimon/quizzy/backend/internal/config"
	"github.com/LedLimon/quizzy/backend/internal/diagnostics"
)

// StartCatalog polls the durable schedule on startup and after restarts.
// One worker per configured feed keeps a slow site out of other sites' way.
func StartCatalog(ctx context.Context, pool *pgxpool.Pool, cfg config.Config, now func() time.Time, feeds ...catalog.Feed) func() {
	syncer := catalog.Syncer{Pool: pool, Now: now, Interval: cfg.ImportInterval, HorizonDays: cfg.ImportHorizonDays}
	ctx, cancel := context.WithCancel(ctx)
	var workers sync.WaitGroup
	for _, feed := range feeds {
		workers.Go(func() {
			ticker := time.NewTicker(min(cfg.ImportInterval, time.Minute))
			defer ticker.Stop()
			for {
				if err := syncer.RunDue(ctx, feed); err != nil && ctx.Err() == nil {
					diagnostics.Failure("", "catalog", err)
				}
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
				}
			}
		})
	}
	return func() { cancel(); workers.Wait() }
}
