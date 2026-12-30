package games

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/LedLimon/quizzy/backend/internal/booking"
	"github.com/LedLimon/quizzy/backend/internal/catalog"
	"github.com/LedLimon/quizzy/backend/internal/identity"
	"github.com/LedLimon/quizzy/backend/internal/teams"
)

// CatalogUnavailable carries only the public explanation shown in the catalog.
type CatalogUnavailable struct{ Reason string }

func (e *CatalogUnavailable) Error() string { return e.Reason }
func (e *CatalogUnavailable) Unwrap() error { return ErrState }

func (s Service) ListCatalog(ctx context.Context, teamID string, caller identity.Actor, f catalog.Filters) (catalog.Suggestions, error) {
	var result catalog.Suggestions
	err := s.withActor(ctx, teamID, caller, teams.ManageTeam, gameTx{snapshot: true}, func(tx pgx.Tx, a actor) error {
		zone, err := time.LoadLocation(a.timeZone)
		if err != nil {
			return err
		}
		now := s.Access.Now().In(zone)
		start := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, zone)
		end := start.AddDate(0, 0, 14)
		if f.From == nil {
			f.From = &start
		}
		if f.To == nil {
			f.To = &end
		}
		if !f.To.After(*f.From) {
			return invalidField("to", "Верхняя граница должна быть позже нижней")
		}
		if f.Format != "" && f.Format != "OFFLINE" && f.Format != "ONLINE" {
			return invalidField("format", "Выбери очную или онлайн-игру")
		}
		result, err = catalog.List(ctx, tx, a.teamID, f, now)
		return err
	})
	return result, err
}

// ResolveTask already owns the game, team and task locks. Hold the source
// row through commit so a later import can only propose a new revision.
func (s Service) resolveSource(ctx context.Context, tx pgx.Tx, a actor, t booking.Task, decision string) error {
	var change catalog.SourceChange
	if t.GameID == nil || json.Unmarshal(t.SourceChange, &change) != nil {
		return ErrState
	}
	d, err := readDraft(ctx, tx, a.teamID, *t.GameID)
	if err != nil {
		return err
	}
	if !a.manages(d) {
		return teams.ErrRoleRequired
	}
	if d.Status != "PUBLISHED" || d.Frozen || !d.StartsAt.After(s.Access.Now()) {
		return ErrState
	}
	if d.CatalogEventID == nil || *d.CatalogEventID != change.EventID || d.Version != change.GameVersion {
		return ErrVersion
	}
	var data, patch json.RawMessage
	var deadlineOverride bool
	err = tx.QueryRow(ctx, `SELECT c.data,t.data->'patch',b.overrides ? 'bookingDeadlineAt'
 FROM catalog_event c JOIN game_source_snapshot b ON b.game_id=$3
 JOIN captain_task t ON t.game_id=b.game_id AND t.id=$4
 WHERE c.id=$1 AND c.version=$2 FOR SHARE OF c`, change.EventID, change.Version, d.ID, t.ID).Scan(&data, &patch, &deadlineOverride)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrVersion
	}
	if err != nil {
		return err
	}
	if decision == "REJECT_SOURCE" {
		_, err = tx.Exec(ctx, `UPDATE game_source_snapshot SET rejected_version=$2 WHERE game_id=$1`, d.ID, change.Version)
		return err
	}
	// A template deadline is relative to kickoff. A captain's absolute
	// deadline stays put and is subject to normal game validation.
	if d.BookingDeadlineAt != nil && !deadlineOverride {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(patch, &fields); err != nil {
			return err
		}
		if raw, ok := fields["startsAt"]; ok {
			var start time.Time
			if err := json.Unmarshal(raw, &start); err != nil {
				return err
			}
			fields["bookingDeadlineAt"], err = json.Marshal(start.Add(d.BookingDeadlineAt.Sub(d.StartsAt)))
			if err != nil {
				return err
			}
			patch, err = json.Marshal(fields)
			if err != nil {
				return err
			}
		}
	}
	if _, err = s.applyEdit(ctx, tx, a, d, patch, change.Version); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE game_source_snapshot SET accepted_data=$2,accepted_version=$3 WHERE game_id=$1`, d.ID, data, change.Version)
	return err
}
