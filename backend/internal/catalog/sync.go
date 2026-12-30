package catalog

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Feed is an explicitly approved provider/city pair, shared by all teams.
// MinInterval can slow down the configured cadence for an individual site.
type Feed struct {
	Provider    QuizProvider
	City        City
	Direct      bool
	MinInterval time.Duration
}

type Syncer struct {
	Pool        *pgxpool.Pool
	Now         func() time.Time
	Interval    time.Duration
	HorizonDays int
}

type importRun struct {
	Feed
	id, code        string
	start, from, to time.Time
	interval        time.Duration
}

// RunDue is safe to call on startup and concurrently from multiple instances.
// Reserve the period before any I/O. Failed attempts also consume the period.
func (s Syncer) RunDue(ctx context.Context, feed Feed) error {
	r := importRun{Feed: feed, code: feed.Provider.Code(), start: s.Now(), interval: max(s.Interval, feed.MinInterval)}
	loc, err := time.LoadLocation(feed.City.TimeZone)
	if err != nil || feed.City.TimeZone == "" || loc == time.Local || r.interval <= 0 ||
		s.HorizonDays <= 0 || strings.TrimSpace(r.code) == "" || strings.TrimSpace(feed.City.Name) == "" {
		return ErrInterval
	}
	y, m, d := r.start.In(loc).Date()
	r.from = time.Date(y, m, d, 0, 0, 0, 0, loc)
	r.to = r.from.AddDate(0, 0, s.HorizonDays)
	if err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		return r.reserve(ctx, tx)
	}); err != nil || r.id == "" {
		return err
	}

	fetchCtx, cancel := context.WithTimeout(ctx, min(15*time.Minute, r.interval))
	batch, fetchErr := feed.Provider.Fetch(fetchCtx, feed.City, r.from, r.to)
	if fetchErr == nil {
		fetchErr = fetchCtx.Err()
	}
	cancel()
	if fetchErr == nil {
		fetchErr = r.prepare(&batch)
	}
	if fetchErr == nil {
		err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
			return r.apply(ctx, tx, batch, s.Now(), false)
		})
		if err == nil {
			return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
				return RefreshReviews(ctx, tx, nil, r.City.Name, s.Now())
			})
		}
	}

	// Finalize even on shutdown or a rolled-back batch. Do not copy raw
	// transport/database errors (possibly containing credentials) into the DB.
	reason := "storage"
	if fetchErr != nil {
		reason = "fetch"
		if errors.Is(fetchErr, ErrSchedule) {
			reason = "schedule"
		}
	}
	finishCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer stop()
	finishErr := pgx.BeginFunc(finishCtx, s.Pool, func(tx pgx.Tx) error {
		return r.apply(finishCtx, tx, ImportBatch{Warnings: []string{reason}}, s.Now(), errors.Is(fetchErr, ErrSchedule))
	})
	return errors.Join(fetchErr, err, finishErr)
}

// Serialize only short database operations. In particular two providers
// discovering the same event cannot both create it before either commits.
func (r importRun) lockCity(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(38,hashtext($1))`, r.City.Name)
	return err
}

func (r *importRun) reserve(ctx context.Context, tx pgx.Tx) error {
	if err := r.lockCity(ctx, tx); err != nil {
		return err
	}
	var last time.Time
	err := tx.QueryRow(ctx, `SELECT started_at FROM import_run
        WHERE provider=$1 AND city=$2 ORDER BY started_at DESC LIMIT 1`, r.code, r.City.Name).Scan(&last)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if !last.IsZero() && r.start.Before(last.Add(r.interval)) {
		return nil
	}
	// Recover a run abandoned by a previous process. Only a RUNNING owner
	// can commit, even if a late fetch returns after this replacement.
	_, err = tx.Exec(ctx, `UPDATE import_run SET status='FAILED',finished_at=$3,
        problems=1,warnings='["interrupted"]' WHERE provider=$1 AND city=$2 AND status='RUNNING'`, r.code, r.City.Name, r.start)
	if err != nil {
		return err
	}
	return tx.QueryRow(ctx, `INSERT INTO import_run(provider,city,time_zone,from_inclusive,to_exclusive,started_at,status)
        VALUES ($1,$2,$3,$4,$5,$6,'RUNNING') RETURNING id`, r.code, r.City.Name, r.City.TimeZone, r.from, r.to, r.start).Scan(&r.id)
}

func (r importRun) prepare(b *ImportBatch) error {
	if b.Provider != r.code || b.City != r.City || !b.FromInclusive.Equal(r.from) ||
		!b.ToExclusive.Equal(r.to) || b.ReadAt.IsZero() || len(b.Sources) == 0 {
		return ErrSchedule
	}
	// Overlapping pages can list a key twice. Contradictory variants have
	// no reliable order, so preserve the last known event and flag the run.
	seen := make(map[string]ExternalQuizEvent)
	conflict := make(map[string]bool)
	unique := make([]ExternalQuizEvent, 0, len(b.Events))
	for _, e := range b.Events {
		if e.Provider != r.code || strings.TrimSpace(e.ExternalKey) == "" || len(e.Sources) == 0 ||
			strings.TrimSpace(e.Title) == "" || e.TimeZone != r.City.TimeZone || e.StartsAt.Before(r.from) || !e.StartsAt.Before(r.to) {
			return ErrSchedule
		}
		if prev, ok := seen[e.ExternalKey]; ok {
			prev.Sources, e.Sources = nil, nil
			if !conflict[e.ExternalKey] && !reflect.DeepEqual(prev, e) {
				b.WarnEvent(e.ExternalKey, "conflicting event key: "+e.ExternalKey)
				conflict[e.ExternalKey] = true
			}
			continue
		}
		unique = append(unique, e)
		seen[e.ExternalKey] = e
	}
	b.Events = slices.DeleteFunc(unique, func(e ExternalQuizEvent) bool { return conflict[e.ExternalKey] })
	return nil
}

func (r importRun) apply(ctx context.Context, tx pgx.Tx, b ImportBatch, now time.Time, unrecognized bool) error {
	if err := r.lockCity(ctx, tx); err != nil {
		return err
	}
	var running bool
	if err := tx.QueryRow(ctx, `SELECT status='RUNNING' FROM import_run WHERE id=$1`, r.id).Scan(&running); err != nil || !running {
		return err
	}

	status := "OK"
	var readAt *time.Time
	if !b.ReadAt.IsZero() {
		readAt = &b.ReadAt
	}
	switch {
	case readAt == nil:
		status = "FAILED"
	// A fresh detail page must not mask a stale listing.
	case slices.ContainsFunc(b.Sources, func(src Source) bool { return !src.ReadAt.Add(2 * r.interval).After(now) }):
		status = "STALE"
	case !b.Complete || len(b.Warnings) > 0:
		status = "PARTIAL"
	case len(b.Events) == 0:
		status = "EMPTY"
	}

	changed, problems := 0, len(b.Warnings)
	if status != "OK" {
		problems = max(problems, 1)
	}
	if status == "OK" || status == "PARTIAL" {
		for _, e := range b.Events {
			updated, review, err := r.store(ctx, tx, e, b, status == "PARTIAL")
			if err != nil {
				return err
			}
			if updated {
				changed++
			}
			if review {
				problems++
			}
		}
	}
	// Preserve the last known facts and observation time for rejected rows.
	// A parse failure affects only this provider and the requested window.
	if unrecognized || status == "PARTIAL" && len(b.review) > 0 {
		_, err := tx.Exec(ctx, `UPDATE source_event s SET review_reason=CASE WHEN $1 THEN 'SCHEDULE' ELSE $2::jsonb->>s.external_key END
			FROM catalog_event c WHERE c.id=s.catalog_event_id AND c.city=$3 AND s.provider=$4
			AND s.starts_at >= $5 AND s.starts_at < $6 AND s.last_run_id<>$7
			AND ($1 OR $2::jsonb ? s.external_key)`, unrecognized, b.review, r.City.Name, r.code, r.from, r.to, r.id)
		if err != nil {
			return err
		}
	}
	// A blank, unrecognized, partial or old schedule cannot prove absence.
	if status == "OK" {
		tag, err := tx.Exec(ctx, `UPDATE source_event s SET missing_since=$1 FROM catalog_event c
            WHERE s.catalog_event_id=c.id AND c.city=$2 AND s.provider=$3 AND s.last_run_id<>$4
              AND s.starts_at >= $5 AND s.starts_at < $6 AND s.missing_since IS NULL`,
			now, r.City.Name, r.code, r.id, r.from, r.to)
		if err != nil {
			return err
		}
		problems += int(tag.RowsAffected())
	}
	if err := r.refresh(ctx, tx, now, status == "OK"); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `UPDATE import_run SET status=$2,finished_at=$3,found=$4,changed=$5,
        problems=$6,read_at=$7,sources=coalesce($8::jsonb,'[]'),warnings=coalesce($9::jsonb,'[]') WHERE id=$1`,
		r.id, status, now, len(b.Events), changed, problems, readAt, b.Sources, b.Warnings)
	return err
}
