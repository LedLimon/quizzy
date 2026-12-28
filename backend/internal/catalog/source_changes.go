package catalog

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

type SourceChange struct {
	EventID     string        `json:"catalogEventId"`
	Version     int64         `json:"catalogVersion"`
	GameVersion int64         `json:"gameVersion"`
	Changes     []FieldChange `json:"changes"`
}

type FieldChange struct {
	Field      string  `json:"field"`
	Before     *string `json:"before"`
	After      *string `json:"after"`
	Overridden bool    `json:"overridden"`
}

type review struct {
	SourceChange
	team                            string
	captain                         *string
	previous, current               ExternalQuizEvent
	overrides                       map[string]json.RawMessage
	missing, conflicting, cancelled bool
	similar                         []string
}

func (r review) proposal() (string, string) {
	switch {
	case r.cancelled:
		return "SOURCE_CANCELLED", "В афише указана отмена. Проверь игру."
	case r.missing:
		return "SOURCE_MISSING", "Игра пропала из афиши."
	case len(r.similar) > 0:
		return "POSSIBLE_DUPLICATE", "Проверь возможное совпадение с другой игрой: " + strings.Join(r.similar, ", ")
	case r.conflicting:
		return "POSSIBLE_DUPLICATE", "Источники расходятся. Проверь, что это одна игра."
	case len(r.Changes) > 0:
		return "SOURCE_CHANGED", "Организатор изменил условия игры."
	}
	return "", ""
}

// The baseline is the last accepted source, never the locally edited game.
// Keep the exact patch private. Only human-readable values go to the client.
func (r *review) diff() map[string]any {
	before, after := r.previous.conditions(), r.current.conditions()
	patch := map[string]any{}
	r.Changes = []FieldChange{}
	for key, value := range after {
		if reflect.DeepEqual(before[key], value) {
			continue
		}
		_, manual := r.overrides[key]
		r.Changes = append(r.Changes, FieldChange{key, display(key, before[key], r.previous), display(key, value, r.current), manual})
		if !manual {
			patch[key] = value
		}
	}
	slices.SortFunc(r.Changes, func(a, b FieldChange) int { return strings.Compare(a.Field, b.Field) })
	return patch
}

func display(key string, v any, e ExternalQuizEvent) *string {
	if key == "price" {
		label := priceLabel(e.Price)
		if e.Surcharge != nil {
			label += " + " + priceLabel(e.Surcharge.Price)
		}
		return &label
	}
	switch x := v.(type) {
	case *string:
		return x
	case *int:
		if x == nil {
			return nil
		}
		return new(fmt.Sprint(*x))
	case *time.Time:
		if x == nil {
			return nil
		}
		return display(key, *x, e)
	case time.Time:
		if loc, err := time.LoadLocation(e.TimeZone); err == nil {
			x = x.In(loc)
		}
		return new(x.Format("02.01.2006 15:04 MST"))
	case string:
		return &x
	}
	return nil
}

func priceLabel(p Price) string {
	label := map[string]string{"PER_PERSON": "с человека", "PER_TEAM": "за команду", "FREE": "бесплатно", "UNKNOWN": "неизвестно"}[p.Unit]
	if n := p.AmountKopecks; n != nil {
		label = fmt.Sprintf("%d,%02d ₽ %s", *n/100, *n%100, label)
	}
	if p.SourceText != "" {
		label += " (" + p.SourceText + ")"
	}
	return label
}

// Import commits before taking game locks. Reconcile again when listing
// tasks to cover a restart between those transactions or a concurrent edit.
// Lock games in the same order as publication, then read the current facts.
func RefreshReviews(ctx context.Context, tx pgx.Tx, team *string, city string, now time.Time) error {
	rows, err := tx.Query(ctx, `SELECT g.id FROM game g JOIN game_source_snapshot b ON b.game_id=g.id
 JOIN catalog_event c ON c.id=g.catalog_event_id
 LEFT JOIN captain_task t ON t.team_id=g.team_id AND t.reason_key='source:'||g.id AND t.status='OPEN'
 WHERE ($1::uuid IS NULL OR g.team_id=$1) AND ($2='' OR c.city=$2)
 AND g.status='PUBLISHED' AND g.roster_frozen_at IS NULL AND g.starts_at>$3
 AND c.version<>b.accepted_version AND c.version IS DISTINCT FROM b.rejected_version
 AND (t.id IS NULL OR (t.data->'sourceChange'->>'catalogVersion')::bigint<>c.version
 OR (t.data->'sourceChange'->>'gameVersion')::bigint<>g.version)
 ORDER BY g.id FOR UPDATE OF g`, team, city, now)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := refreshReview(ctx, tx, id, now); err != nil {
			return err
		}
	}
	return nil
}

func refreshReview(ctx context.Context, tx pgx.Tx, id string, now time.Time) error {
	var r review
	err := tx.QueryRow(ctx, `SELECT g.team_id,g.version,g.captain_id,c.id,c.version,c.data,c.missing,c.conflicting,
 EXISTS(SELECT FROM source_event s WHERE s.catalog_event_id=c.id AND s.data->>'Cancelled'='true'),
 `+similarCards+`,b.accepted_data,b.overrides
 FROM game g JOIN game_source_snapshot b ON b.game_id=g.id JOIN catalog_event c ON c.id=g.catalog_event_id
 WHERE g.id=$1 AND g.status='PUBLISHED' AND g.roster_frozen_at IS NULL AND g.starts_at>$2
 AND c.version<>b.accepted_version AND c.version IS DISTINCT FROM b.rejected_version`, id, now).
		Scan(&r.team, &r.GameVersion, &r.captain, &r.EventID, &r.Version, &r.current, &r.missing, &r.conflicting, &r.cancelled,
			&r.similar, &r.previous, &r.overrides)
	if err == pgx.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	patch := r.diff()
	kind, msg := r.proposal()
	key := "source:" + id
	if kind == "" {
		_, err = tx.Exec(ctx, `UPDATE captain_task SET status='DISMISSED',version=version+1,updated_at=clock_timestamp()
  WHERE team_id=$1 AND reason_key=$2 AND status='OPEN'`, r.team, key)
		return err
	}
	data := map[string]any{"sourceChange": r.SourceChange, "message": msg, "urgent": kind == "SOURCE_CANCELLED", "patch": patch}
	_, err = tx.Exec(ctx, `INSERT INTO captain_task(team_id,game_id,assignee_id,kind,reason_key,data)
 VALUES ($1,$2,$3,$4,$5,$6) ON CONFLICT(team_id,reason_key) DO UPDATE SET
 status='OPEN',kind=excluded.kind,assignee_id=excluded.assignee_id,data=excluded.data,
 version=captain_task.version+1,updated_at=clock_timestamp()
 WHERE captain_task.status<>'OPEN' OR captain_task.data<>excluded.data`, r.team, id, r.captain, kind, key, data)
	return err
}
