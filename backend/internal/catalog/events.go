package catalog

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// A provider key remains authoritative across moves. Never silently reassign
// it, even when the new time and venue match another event.
func (r importRun) store(ctx context.Context, tx pgx.Tx, e ExternalQuizEvent, batch []ExternalQuizEvent, partial bool) (bool, bool, error) {
	var id, city string
	var previous time.Time
	err := tx.QueryRow(ctx, `SELECT c.id,c.city,s.observed_at FROM source_event s
        JOIN catalog_event c ON c.id=s.catalog_event_id WHERE s.provider=$1 AND s.external_key=$2`,
		r.code, e.ExternalKey).Scan(&id, &city, &previous)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return false, false, err
	}

	// A cached page's timestamp is provenance, not a change to the event.
	sources := e.Sources
	observed := sources[0].ReadAt
	for _, s := range sources {
		if s.ReadAt.Before(observed) {
			observed = s.ReadAt
		}
	}
	if city != "" && city != r.City.Name || observed.Before(previous) {
		return false, false, ErrSchedule
	}
	e.Sources = nil
	data, err := json.Marshal(e)
	if err != nil {
		return false, false, err
	}
	fingerprint := sha256.Sum256(data)
	var ambiguous bool
	if id == "" {
		id, ambiguous, err = r.match(ctx, tx, e, data, batch)
		if err != nil {
			return false, false, err
		}
	}

	var changed bool
	err = tx.QueryRow(ctx, `WITH saved AS (
        INSERT INTO source_event(provider,external_key,catalog_event_id,direct,starts_at,data,
            fingerprint,sources,observed_at,stale_at,partial,last_run_id)
        VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)
        ON CONFLICT (provider,external_key) DO UPDATE SET
            direct=excluded.direct,starts_at=excluded.starts_at,data=excluded.data,
            fingerprint=excluded.fingerprint,sources=excluded.sources,observed_at=excluded.observed_at,
            stale_at=excluded.stale_at,missing_since=NULL,partial=excluded.partial,last_run_id=excluded.last_run_id,
            version=source_event.version+(source_event.fingerprint<>excluded.fingerprint)::int
        WHERE source_event.catalog_event_id=excluded.catalog_event_id
        RETURNING *
    ), history AS (
        INSERT INTO source_event_version(provider,external_key,version,run_id,observed_at,sources,data,fingerprint)
        SELECT provider,external_key,version,last_run_id,observed_at,sources,data,fingerprint FROM saved
        ON CONFLICT DO NOTHING RETURNING 1
    ) SELECT EXISTS(SELECT FROM history) FROM saved`, r.code, e.ExternalKey, id, r.Direct, e.StartsAt, data,
		fingerprint[:], sources, observed, observed.Add(2*r.interval), partial, r.id).Scan(&changed)
	return changed, ambiguous || e.Cancelled, err
}

func normalized(v string) string {
	return strings.ToLower(strings.Join(strings.Fields(v), " "))
}

// Empty fields are never evidence of equality. A similar card with a
// different time or incomplete identity stays separate for manual review.
func compare(a, b ExternalQuizEvent) (exact, possible bool) {
	same := func(x, y string) bool { return normalized(x) != "" && normalized(x) == normalized(y) }
	conflict := func(x, y string) bool { return normalized(x) != "" && normalized(y) != "" && !same(x, y) }
	organizer := same(a.Organizer, b.Organizer)
	numbered := same(a.League, b.League) && same(a.Number, b.Number)
	slot := a.StartsAt.Equal(b.StartsAt)
	venue := same(a.Venue, b.Venue)
	exact = organizer && numbered && slot && venue && !conflict(a.Address, b.Address) &&
		!conflict(a.Series, b.Series) && !conflict(a.Season, b.Season) && !conflict(a.Format, b.Format)
	possible = organizer && (numbered || slot && (venue || same(a.Title, b.Title))) ||
		slot && venue && same(a.Title, b.Title) && !conflict(a.Organizer, b.Organizer)
	return exact, possible
}

func (r importRun) match(ctx context.Context, tx pgx.Tx, e ExternalQuizEvent, data []byte, batch []ExternalQuizEvent) (string, bool, error) {
	rows, err := tx.Query(ctx, `SELECT c.id,c.data,cardinality(c.ambiguous_with)>0 OR c.conflicting
        FROM catalog_event c WHERE c.city=$1 AND c.starts_at >= $2 AND c.starts_at < $3
        AND NOT EXISTS (SELECT FROM source_event s WHERE s.catalog_event_id=c.id AND s.provider=$4)`,
		r.City.Name, r.from, r.to, r.code)
	if err != nil {
		return "", false, err
	}
	defer rows.Close()
	candidates := []string{}
	var id string
	for rows.Next() {
		var other ExternalQuizEvent
		var candidate string
		var uncertain bool
		if err := rows.Scan(&candidate, &other, &uncertain); err != nil {
			return "", false, err
		}
		exact, possible := compare(e, other)
		if possible {
			candidates = append(candidates, candidate)
		}
		if exact && !uncertain {
			id = candidate
			// The match must also be unique in the incoming schedule.
			for _, row := range batch {
				if equal, _ := compare(row, other); equal && row.ExternalKey != e.ExternalKey {
					id = ""
					break
				}
			}
		}
	}
	if err := rows.Err(); err != nil {
		return "", false, err
	}
	if id != "" && len(candidates) == 1 {
		return id, false, nil
	}
	err = tx.QueryRow(ctx, `INSERT INTO catalog_event(city,time_zone,starts_at,data,ambiguous_with)
        VALUES($1,$2,$3,$4,$5) RETURNING id`, r.City.Name, r.City.TimeZone, e.StartsAt, data, candidates).Scan(&id)
	if err != nil || len(candidates) == 0 {
		return id, false, err
	}
	_, err = tx.Exec(ctx, `UPDATE catalog_event SET ambiguous_with=array_append(ambiguous_with,$1),version=version+1
        WHERE id=ANY($2::uuid[])`, id, candidates)
	return id, true, err
}

// Keep each source's evidence. Prefer the direct organizer and a stable
// tie-breaker, so alternating imports cannot flip a card back and forth.
func (r importRun) refresh(ctx context.Context, tx pgx.Tx, now time.Time) error {
	rows, err := tx.Query(ctx, `SELECT c.id,s.data,s.partial,s.stale_at <= $2,s.missing_since IS NOT NULL,
            cardinality(c.ambiguous_with)>0
        FROM catalog_event c JOIN source_event s ON s.catalog_event_id=c.id
        WHERE c.city=$1 AND (c.starts_at >= $3 AND c.starts_at < $4
            OR EXISTS (SELECT FROM source_event v WHERE v.catalog_event_id=c.id AND v.last_run_id=$5))
        ORDER BY c.id,s.direct DESC,s.provider`, r.City.Name, now, r.from, r.to, r.id)
	if err != nil {
		return err
	}
	defer rows.Close()
	type card struct {
		event                                           ExternalQuizEvent
		partial, stale, missing, ambiguous, conflicting bool
	}
	cards := map[string]*card{}
	for rows.Next() {
		var id string
		var c card
		if err := rows.Scan(&id, &c.event, &c.partial, &c.stale, &c.missing, &c.ambiguous); err != nil {
			return err
		}
		if first := cards[id]; first != nil {
			if exact, _ := compare(first.event, c.event); !exact || first.event.Cancelled != c.event.Cancelled {
				first.conflicting = true
			}
		} else {
			cards[id] = &c
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	var updates pgx.Batch
	for id, c := range cards {
		status := "ACTIVE"
		switch {
		case c.event.Cancelled:
			status = "CANCELLED"
		case c.stale || c.missing || c.partial || c.ambiguous || c.conflicting:
			status = "CHECK_REQUIRED"
		}
		updates.Queue(`UPDATE catalog_event SET data=$2,starts_at=$3,version=version+1,
                status=$4,stale=$5,missing=$6,conflicting=$7,time_zone=$8
            WHERE id=$1 AND (data,status,stale,missing,conflicting)
                IS DISTINCT FROM ($2::jsonb,$4::text,$5::boolean,$6::boolean,$7::boolean)`,
			id, c.event, c.event.StartsAt, status, c.stale, c.missing, c.conflicting, c.event.TimeZone)
	}
	return tx.SendBatch(ctx, &updates).Close()
}
