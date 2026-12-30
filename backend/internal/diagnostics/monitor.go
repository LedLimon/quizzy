package diagnostics

import (
	"context"
	_ "embed"
	"log/slog"
	"runtime"
	"runtime/metrics"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/LedLimon/quizzy/backend/internal/catalog"
)

//go:embed signals.sql
var signals string

type monitor struct {
	db       *pgxpool.Pool
	interval time.Duration
	feeds    []catalog.Feed
	started  time.Time
}

// Start samples independently of traffic, including when delivery is disabled.
// No administrative handler or credentials are exposed on the application port.
func Start(ctx context.Context, db *pgxpool.Pool, interval time.Duration, feeds ...catalog.Feed) func() {
	m := monitor{db, interval, feeds, time.Now()}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()
		for {
			m.sample(ctx)
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return func() { cancel(); <-done }
}

func (m monitor) sample(ctx context.Context) {
	id := uuid.NewString()
	log := slog.With("requestId", id)
	stats := m.db.Stat()
	mem := []metrics.Sample{{Name: "/memory/classes/total:bytes"}, {Name: "/memory/classes/heap/released:bytes"}}
	metrics.Read(mem)
	log.Info("metric", "operation", "runtime", "code", "OK", "goroutines", runtime.NumGoroutine(),
		"goMemoryBytes", mem[0].Value.Uint64()-mem[1].Value.Uint64(),
		"poolInUse", stats.AcquiredConns(), "poolMax", stats.MaxConns(),
		"poolWaitSecondsTotal", stats.EmptyAcquireWaitTime().Seconds(),
		"poolWaitsTotal", stats.EmptyAcquireCount(), "poolCanceledTotal", stats.CanceledAcquireCount())
	// Always emit process metrics even if waiting for a connection times out.
	for _, check := range []struct {
		name string
		run  func(context.Context, *slog.Logger) error
	}{{"database", m.database}, {"delivery", m.delivery}, {"import", m.imports}} {
		timeout, cancel := context.WithTimeout(ctx, 2*time.Second)
		err := check.run(timeout, log.With("operation", check.name))
		cancel()
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			Failure(id, check.name, err)
		}
	}
}

func (m monitor) database(ctx context.Context, log *slog.Logger) error {
	var blocked, deadlocks int64
	if err := m.db.QueryRow(ctx, `SELECT (SELECT count(*) FROM pg_stat_activity
		WHERE datname=current_database() AND wait_event_type='Lock'), deadlocks
		FROM pg_stat_database WHERE datname=current_database()`).Scan(&blocked, &deadlocks); err != nil {
		return err
	}
	log.Info("metric", "code", "OK", "lockWaiters", blocked, "deadlocksTotal", deadlocks)
	if blocked > 0 {
		log.Warn("alert", "code", "DB_BLOCKED", "items", blocked)
	}
	return nil
}

func (m monitor) delivery(ctx context.Context, log *slog.Logger) error {
	rows, err := m.db.Query(ctx, signals)
	if err != nil {
		return err
	}
	defer rows.Close()
	var alerts int
	for rows.Next() {
		var code string
		var team, game *string
		var count int64
		var seconds float64
		if err := rows.Scan(&code, &team, &game, &count, &seconds); err != nil {
			return err
		}
		signal := log.With("code", code, "teamId", team, "gameId", game, "items", count, "seconds", seconds)
		signal.Info("metric")
		if code == "PIN_LAG" && seconds <= 60 ||
			(code == "NOTIFICATION_LAG" || code == "BOOKING_CHECK_LAG") && seconds <= 120 {
			continue
		}
		alerts++
		signal.Warn("alert")
	}
	if err := rows.Err(); err != nil {
		return err
	}
	log.Info("metric", "code", "SAMPLED", "alerts", alerts)
	return nil
}

// Only configured schedules can miss a run. Use the same lower bound as
// Syncer.RunDue. Correlate with import_run by UUID, never URL, city or provider.
func (m monitor) imports(ctx context.Context, log *slog.Logger) error {
	for i, feed := range m.feeds {
		var last *time.Time
		var run *string
		var first time.Time
		var failures int
		err := m.db.QueryRow(ctx, `WITH history AS (
			SELECT id,status,started_at FROM import_run WHERE provider=$1 AND city=$2
		)
		SELECT (SELECT id FROM history ORDER BY started_at DESC LIMIT 1),
			max(started_at) FILTER(WHERE status='OK'), coalesce(min(started_at),$3),
			count(*) FILTER(WHERE status NOT IN ('OK','RUNNING'))
		FROM history`, feed.Provider.Code(), feed.City.Name, m.started).Scan(&run, &last, &first, &failures)
		if err != nil {
			return err
		}
		since := first
		if last != nil {
			since = *last
		}
		interval := max(m.interval, feed.MinInterval)
		elapsed := time.Since(since)
		signal := log.With("feed", i, "runId", run, "lastSuccessAt", last, "seconds", elapsed.Seconds(), "intervalSeconds", interval.Seconds())
		signal.Info("metric", "code", "SAMPLED")
		if elapsed/2 >= interval || last == nil && failures >= 2 {
			signal.Warn("alert", "code", "IMPORT_MISSED")
		}
	}
	return nil
}
