package main

import (
	"context"
	"errors"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/LedLimon/quizzy/backend/internal/app"
	"github.com/LedLimon/quizzy/backend/internal/catalog"
	"github.com/LedLimon/quizzy/backend/internal/catalog/providers"
	"github.com/LedLimon/quizzy/backend/internal/config"
	"github.com/LedLimon/quizzy/backend/internal/diagnostics"
	"github.com/LedLimon/quizzy/backend/internal/storage"
)

func main() {
	diagnostics.Configure(os.Stderr)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1:])
	stop()
	if err != nil {
		diagnostics.Failure("", "quizbot", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	return runWithCatalog(ctx, args, time.Now)
}

func runWithCatalog(ctx context.Context, args []string, now func() time.Time, feeds ...catalog.Feed) error {
	if len(args) != 1 || (args[0] != "serve" && args[0] != "migrate") {
		return errors.New("usage: quizbot migrate|serve")
	}
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		return err
	}
	pool, err := storage.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()

	if args[0] == "migrate" {
		return storage.Migrate(ctx, pool)
	}
	if cfg.ImportSPBEnabled && feeds == nil {
		feeds, err = providers.SaintPetersburg()
		if err != nil {
			return err
		}
	}
	stopMonitor := diagnostics.Start(ctx, pool, cfg.ImportInterval, feeds...)
	defer stopMonitor()
	stopLifecycle := app.StartLifecycle(ctx, pool, time.Now)
	defer stopLifecycle()
	stopCatalog := app.StartCatalog(ctx, pool, cfg, now, feeds...)
	defer stopCatalog()
	mux := app.New(pool, cfg, time.Now)
	stop, err := app.StartTelegram(ctx, mux, pool, cfg)
	if err != nil {
		return err
	}
	defer stop()
	return serve(ctx, cfg.HTTPAddr, diagnostics.HTTP(mux))
}

func serve(ctx context.Context, addr string, handler http.Handler) error {
	srv := &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       time.Minute,
	}
	done := make(chan error, 1)
	go func() { done <- srv.ListenAndServe() }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdown); err != nil {
			srv.Close()
			return err
		}
		if err := <-done; !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	}
}
