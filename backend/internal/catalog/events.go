package catalog

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// A provider key remains authoritative across moves. Never silently reassign
// it, even when the new time and venue match another event.
func (r importRun) store(ctx context.Context, tx pgx.Tx, e ExternalQuizEvent, batch ImportBatch, partial bool) (bool, bool, error) {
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
		id, ambiguous, err = r.match(ctx, tx, e, data, batch.Events)
		if err != nil {
			return false, false, err
		}
	}

	var changed bool
	err = tx.QueryRow(ctx, `WITH saved AS (
        INSERT INTO source_event(provider,external_key,catalog_event_id,direct,starts_at,data,
            fingerprint,sources,observed_at,stale_at,partial,last_run_id,review_reason)
        VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)
        ON CONFLICT (provider,external_key) DO UPDATE SET
            direct=excluded.direct,starts_at=excluded.starts_at,data=excluded.data,
            fingerprint=excluded.fingerprint,sources=excluded.sources,observed_at=excluded.observed_at,
            stale_at=excluded.stale_at,missing_since=NULL,partial=excluded.partial,last_run_id=excluded.last_run_id,
            review_reason=excluded.review_reason,
            version=source_event.version+(source_event.fingerprint<>excluded.fingerprint)::int
        WHERE source_event.catalog_event_id=excluded.catalog_event_id
        RETURNING *
    ), history AS (
        INSERT INTO source_event_version(provider,external_key,version,run_id,observed_at,sources,data,fingerprint)
        SELECT provider,external_key,version,last_run_id,observed_at,sources,data,fingerprint FROM saved
        ON CONFLICT DO NOTHING RETURNING 1
    ) SELECT EXISTS(SELECT FROM history) FROM saved`, r.code, e.ExternalKey, id, r.Direct, e.StartsAt, data,
		fingerprint[:], sources, observed, observed.Add(2*r.interval), partial, r.id, batch.review[e.ExternalKey]).Scan(&changed)
	return changed, ambiguous || e.Cancelled, err
}

func normalized(v string) string {
	return strings.ToLower(strings.Join(strings.Fields(v), " "))
}

func conflict(x, y string) bool {
	x, y = normalized(x), normalized(y)
	return x != "" && y != "" && x != y
}

// Missing or unparseable prices are not contrary evidence.
func priceConflict(a, b Price) bool {
	return a.AmountKopecks != nil && b.AmountKopecks != nil &&
		(*a.AmountKopecks != *b.AmountKopecks || a.Unit != b.Unit)
}

// Empty fields are never evidence of equality. A similar card with a
// different time or incomplete identity stays separate for manual review.
func compare(a, b ExternalQuizEvent) (exact, possible bool) {
	same := func(x, y string) bool { return normalized(x) != "" && normalized(x) == normalized(y) }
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

// A previously observed match needs contrary evidence to disappear. Unknown
// fields cannot rule out either a numbered edition or a shared time slot.
func stillPossible(a, b ExternalQuizEvent) bool {
	if conflict(a.Organizer, b.Organizer) {
		return false
	}
	numbered := !conflict(a.League, b.League) && !conflict(a.Number, b.Number)
	slot := a.StartsAt.Equal(b.StartsAt) && (!conflict(a.Venue, b.Venue) || !conflict(a.Title, b.Title))
	return numbered || slot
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

type catalogCard struct {
	event                               ExternalQuizEvent
	review, stale, missing, conflicting bool
	links                               []string
	providers                           []string
}

func (c *catalogCard) setLink(id string, linked bool) {
	i := slices.Index(c.links, id)
	if linked && i < 0 {
		c.links = append(c.links, id)
	} else if !linked && i >= 0 {
		c.links = slices.Delete(c.links, i, i+1)
	}
}

// Revisit even unchanged keys: a previous release could already have saved
// the correction without retiring the link. Existing IDs never get merged.
func (r importRun) reconcile(cards map[string]*catalogCard, imported []string) {
	// A new match requires the same instant or a nonempty matching number.
	// Old neighbors still need a check after a move outside this window.
	byTime := make(map[time.Time][]string)
	byNumber := make(map[string][]string)
	for id, c := range cards {
		start := c.event.StartsAt.UTC()
		if start.Before(r.from) || !start.Before(r.to) {
			continue
		}
		byTime[start] = append(byTime[start], id)
		if n := normalized(c.event.Number); n != "" {
			byNumber[n] = append(byNumber[n], id)
		}
	}
	for _, id := range imported {
		a := cards[id]
		for _, other := range slices.Concat(a.links, byTime[a.event.StartsAt.UTC()], byNumber[normalized(a.event.Number)]) {
			b := cards[other]
			if id == other || b == nil {
				continue
			}
			if slices.Contains(a.links, other) || slices.Contains(b.links, id) {
				keep := stillPossible(a.event, b.event)
				a.setLink(other, keep)
				b.setLink(id, keep)
				continue
			}
			if slices.ContainsFunc(a.providers, func(p string) bool { return slices.Contains(b.providers, p) }) {
				continue
			}
			if _, possible := compare(a.event, b.event); possible {
				a.setLink(other, true)
				b.setLink(id, true)
			}
		}
	}
}

// Keep each source's evidence. Prefer the direct organizer and a stable
// tie-breaker, so alternating imports cannot flip a card back and forth.
func (r importRun) refresh(ctx context.Context, tx pgx.Tx, now time.Time, full bool) error {
	rows, err := tx.Query(ctx, `WITH imported AS (
            SELECT c.id,c.ambiguous_with FROM catalog_event c JOIN source_event s ON s.catalog_event_id=c.id
            WHERE c.city=$1 AND s.last_run_id=$5
        )
        SELECT c.id,s.data,s.review_reason<>'',s.stale_at <= $2,s.missing_since IS NOT NULL,
            c.ambiguous_with::text[],s.provider,s.last_run_id=$5
        FROM catalog_event c JOIN source_event s ON s.catalog_event_id=c.id
        WHERE c.city=$1 AND (c.starts_at >= $3 AND c.starts_at < $4
            OR c.id IN (SELECT id FROM imported)
            OR ($6 AND c.id IN (SELECT unnest(ambiguous_with) FROM imported)))
        ORDER BY c.id,s.direct DESC,s.provider`, r.City.Name, now, r.from, r.to, r.id, full)
	if err != nil {
		return err
	}
	defer rows.Close()
	cards := map[string]*catalogCard{}
	var imported []string
	for rows.Next() {
		var id, provider string
		var current bool
		var c catalogCard
		if err := rows.Scan(&id, &c.event, &c.review, &c.stale, &c.missing, &c.links, &provider, &current); err != nil {
			return err
		}
		if first := cards[id]; first != nil {
			if exact, _ := compare(first.event, c.event); !exact || first.event.Cancelled != c.event.Cancelled ||
				priceConflict(first.event.Price, c.event.Price) {
				first.conflicting = true
			}
		} else {
			cards[id] = &c
		}
		cards[id].providers = append(cards[id].providers, provider)
		if current {
			imported = append(imported, id)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if full {
		r.reconcile(cards, imported)
	}
	var updates pgx.Batch
	for id, c := range cards {
		status := "ACTIVE"
		switch {
		case c.event.Cancelled:
			status = "CANCELLED"
		case c.stale || c.missing || c.review || len(c.links) > 0 || c.conflicting:
			status = "CHECK_REQUIRED"
		}
		updates.Queue(`UPDATE catalog_event SET data=$2,starts_at=$3,version=version+1,
                status=$4,stale=$5,missing=$6,conflicting=$7,time_zone=$8,ambiguous_with=$9
            WHERE id=$1 AND (data,status,stale,missing,conflicting,ambiguous_with)
                IS DISTINCT FROM ($2::jsonb,$4::text,$5::boolean,$6::boolean,$7::boolean,$9::uuid[])`,
			id, c.event, c.event.StartsAt, status, c.stale, c.missing, c.conflicting, c.event.TimeZone, c.links)
	}
	return tx.SendBatch(ctx, &updates).Close()
}
