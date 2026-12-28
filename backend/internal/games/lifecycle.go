package games

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/LedLimon/quizzy/backend/internal/identity"
	"github.com/LedLimon/quizzy/backend/internal/teams"
)

// ProcessLifecycle can run on multiple servers and after downtime. The game
// itself is the durable schedule. Never act on a pre-lock copy of its times.
func (s Service) ProcessLifecycle(ctx context.Context) error {
	rows, err := s.Pool.Query(ctx, `SELECT team_id, id FROM game
		WHERE status='PUBLISHED' AND starts_at <= $1
		  AND (roster_frozen_at IS NULL OR coalesce(ends_at, starts_at + interval '3 hours') <= $1)
		ORDER BY starts_at, id`, s.Access.Now())
	if err != nil {
		return err
	}
	type dueGame struct{ teamID, id string }
	due, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (dueGame, error) {
		var g dueGame
		err := row.Scan(&g.teamID, &g.id)
		return g, err
	})
	if err != nil {
		return err
	}
	// Release the connection before starting any transactions. A failed
	// refresh for one team must not hold up the rest of the schedule.
	var failures error
	for _, g := range due {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		err := retryTransaction(func() error {
			return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
				// Bound waits on related rows (e.g. the captain during a role change).
				if _, err := tx.Exec(ctx, "SET LOCAL lock_timeout='500ms'"); err != nil {
					return err
				}
				return s.advanceGame(ctx, tx, g.teamID, g.id)
			})
		})
		if err != nil {
			failures = errors.Join(failures, err)
		}
	}
	return failures
}

func (s Service) advanceGame(ctx context.Context, tx pgx.Tx, teamID, gameID string) error {
	// Same lock order as EditGame and CancelGame. A concurrent writer
	// either completes the transition or leaves it for the next pass.
	tag, err := tx.Exec(ctx, `SELECT id FROM game WHERE team_id=$1 AND id=$2 AND status='PUBLISHED'
		FOR UPDATE SKIP LOCKED`, teamID, gameID)
	if err != nil || tag.RowsAffected() == 0 {
		return err
	}
	a := actor{teamID: teamID}
	if err := tx.QueryRow(ctx, "SELECT name FROM team WHERE id=$1 FOR NO KEY UPDATE SKIP LOCKED", teamID).Scan(&a.teamName); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil // another writer owns this team; retry on the next tick
		}
		return err
	}
	d, err := readDraft(ctx, tx, teamID, gameID)
	if err != nil {
		return err
	}
	now := s.Access.Now()
	if d.StartsAt.After(now) {
		return nil
	}
	end := d.end()
	if !end.After(now) {
		return d.archive(ctx, tx, a, "FINISHED", end, nil)
	}
	if d.Frozen {
		return nil
	}
	if err := d.freeze(ctx, tx, a, d.StartsAt); err != nil {
		return err
	}
	if err := d.revokeNotifications(ctx, tx, true); err != nil {
		return err
	}
	_, err = enqueuePin(ctx, tx, a, "start", d.ID)
	return err
}

// freeze runs with the game locked, including when a missed start and
// finish are handled together. No registration is changed or removed.
func (d *draft) freeze(ctx context.Context, tx pgx.Tx, a actor, at time.Time) error {
	if d.Frozen {
		return nil
	}
	// A captain may have left after kickoff but before recovery. The
	// assignment is still historical evidence, never current authority.
	if err := d.loadCaptain(ctx, tx, false); err != nil {
		return err
	}
	captain := d.Captain
	if captain == nil && d.storedCaptainID != nil && at.Equal(d.StartsAt) {
		var person Person
		err := tx.QueryRow(ctx, `SELECT id, display_name FROM team_member
			WHERE team_id=$1 AND id=$2 AND revoked_before > $3 FOR SHARE`, d.TeamID, d.storedCaptainID, at).
			Scan(&person.MemberID, &person.DisplayName)
		if err == nil {
			captain = &person
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
	}
	lineups, err := scheduleLineups(ctx, tx, a.teamID, []scheduledGame{{draft: *d}})
	if err != nil {
		return err
	}
	lineup := lineups[d.ID]
	if lineup.Main == nil {
		lineup.Main = []Participant{}
	}
	if lineup.Waitlist == nil {
		lineup.Waitlist = []Participant{}
	}
	d.snapshot = &gameSnapshot{
		Snapshot: Snapshot{FrozenAt: at, Captain: captain, Lineup: lineup},
		TeamName: a.teamName, Conditions: d.Conditions, BookingStatus: d.BookingStatus,
		ConfirmedSeats: d.ConfirmedSeats, Capacity: d.Capacity,
	}
	tag, err := tx.Exec(ctx, `UPDATE game SET roster_frozen_at=$3, roster_snapshot=$4, updated_at=clock_timestamp()
		WHERE team_id=$1 AND id=$2 AND status='PUBLISHED' AND roster_frozen_at IS NULL`, d.TeamID, d.ID, at, d.snapshot)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrState
	}
	d.Frozen = true
	return nil
}

func (d *draft) archive(ctx context.Context, tx pgx.Tx, a actor, status string, at time.Time, reason *string) error {
	freezeAt := d.StartsAt
	if at.Before(freezeAt) {
		freezeAt = at
	}
	if err := d.freeze(ctx, tx, a, freezeAt); err != nil {
		return err
	}
	err := tx.QueryRow(ctx, `UPDATE game SET status=$3, archived_at=$4, cancellation_reason=$5,
		version=version+1, updated_at=clock_timestamp()
		WHERE team_id=$1 AND id=$2 AND status='PUBLISHED' RETURNING status, version`,
		d.TeamID, d.ID, status, at, reason).Scan(&d.Status, &d.Version)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE captain_task SET status='DISMISSED', version=version+1, updated_at=clock_timestamp()
		WHERE team_id=$1 AND game_id=$2 AND status='OPEN'`, d.TeamID, d.ID); err != nil {
		return err
	}
	if err := d.revokeNotifications(ctx, tx, true); err != nil {
		return err
	}
	if status == "CANCELLED" {
		if err := audit(ctx, tx, a, *d, "GAME_CANCELLED", map[string]any{"version": d.Version, "archivedAt": at}); err != nil {
			return err
		}
		// Recipients are the immutable main list and waitlist on this game.
		if err := d.enqueueEvent(ctx, tx, "GAME_CANCELLED", map[string]any{
			"cancelledBy": a.memberID, "reason": reason, "version": d.Version,
		}); err != nil {
			return err
		}
	}
	_, err = enqueuePin(ctx, tx, a, status, d.ID)
	return err
}

func (s Service) CancelGame(ctx context.Context, teamID, gameID string, caller identity.Actor, cmd Command) (Detail, error) {
	if !validID(gameID) {
		return Detail{}, teams.ErrNotFound
	}
	// Bind non-HTTP callers' keys to the same target as well.
	cmd.Target = gameID + "\x00" + cmd.Target
	var result Detail
	err := s.withActor(ctx, teamID, caller, teams.Participate, gameTx{writeIDs: []string{gameID}}, func(tx pgx.Tx, a actor) error {
		d, err := readDraft(ctx, tx, a.teamID, gameID)
		if err != nil {
			return err
		}
		if !a.manages(d) {
			return teams.ErrRoleRequired
		}
		result, err = runCommand(ctx, tx, a, "cancelGame", cmd, func(body []byte) (Detail, error) {
			var input struct {
				Version int64   `json:"expectedVersion"`
				Reason  *string `json:"reason"`
			}
			fields, err := decodeObject(body, &input, "expectedVersion")
			if err != nil || !exactFields(fields, "expectedVersion", "reason") || input.Version < 1 || input.Version > maxExactInteger {
				return Detail{}, invalidField("", "Укажи версию игры и причину отмены или null")
			}
			if input.Reason != nil && (strings.TrimSpace(*input.Reason) == "" || strings.ContainsRune(*input.Reason, 0)) {
				return Detail{}, invalidField("reason", "Укажи причину отмены или null")
			}
			now := s.Access.Now().UTC().Truncate(time.Microsecond)
			if d.Status != "PUBLISHED" || !d.end().After(now) {
				return Detail{}, ErrState
			}
			if input.Version != d.Version {
				return Detail{}, ErrVersion
			}
			if err := d.archive(ctx, tx, a, "CANCELLED", now, input.Reason); err != nil {
				return Detail{}, err
			}
			return d.archivedDetail(ctx, tx, a)
		})
		return err
	})
	return result, err
}

func (d draft) archivedDetail(ctx context.Context, tx pgx.Tx, a actor) (Detail, error) {
	if d.snapshot == nil || d.snapshot.FrozenAt.IsZero() {
		return Detail{}, teams.ErrNotFound
	}
	entry := scheduledGame{draft: d}
	game, _ := entry.scheduleEntry(a, d.snapshot.Lineup, d.snapshot.FrozenAt)
	game.Actions = Actions{}
	game.BookingAtRisk = false
	var leftID *string
	err := tx.QueryRow(ctx, `SELECT archived_at, cancellation_reason,
		(SELECT id FROM registration WHERE team_id=$1 AND game_id=$2 AND member_id=$3 AND status='LEFT'
		 ORDER BY queue_seq DESC LIMIT 1)
		FROM game WHERE team_id=$1 AND id=$2`, d.TeamID, d.ID, a.memberID).
		Scan(&game.ArchivedAt, &game.CancellationReason, &leftID)
	if err != nil {
		return Detail{}, err
	}
	game.ArchivedAt = utc(game.ArchivedAt)
	if game.MyRegistration == nil && leftID != nil {
		game.MyRegistration, _ = json.Marshal(map[string]any{"registrationId": *leftID, "status": "LEFT", "position": nil})
	}
	return Detail{Game: game, Snapshot: &d.snapshot.Snapshot}, nil
}
