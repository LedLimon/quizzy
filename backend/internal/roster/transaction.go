package roster

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/LedLimon/quizzy/backend/internal/identity"
	"github.com/LedLimon/quizzy/backend/internal/teams"
)

type game struct {
	RosterResult
	status, memberID      string
	startsAt              time.Time
	frozen, waitlist      bool
	minimum, capacity     int
	seats, organizerLimit *int
	nextSeq, version      int64
	action, reason        string
	promoted              []promotion
}

func (g *game) effectiveCapacity() int {
	if g.BookingStatus == "CONFIRMED" && g.seats != nil {
		return min(g.capacity, *g.seats)
	}
	return g.capacity
}

func lookup(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return teams.ErrNotFound
	}
	return err
}

func (s Service) lock(ctx context.Context, tx pgx.Tx, cmd Command, m teams.Membership, manual bool) (*game, error) {
	g := &game{memberID: m.MemberID}
	var assigned bool
	err := tx.QueryRow(ctx, `
		SELECT team_id, id, status, starts_at, roster_frozen_at IS NOT NULL,
			booking_status, confirmed_seats, min_to_book,
			capacity, organizer_limit, waitlist_enabled, next_seq, version, roster_version
		FROM game WHERE team_id=$1 AND id=$2 FOR UPDATE`, m.TeamID, cmd.GameID).
		Scan(&g.TeamID, &g.GameID, &g.status, &g.startsAt, &g.frozen,
			&g.BookingStatus, &g.seats, &g.minimum, &g.capacity, &g.organizerLimit,
			&g.waitlist, &g.nextSeq, &g.version, &g.RosterVersion)
	if err != nil {
		return nil, lookup(err)
	}
	g.Roster.Capacity = g.effectiveCapacity()

	// Protect the team key before locking the membership. KEY SHARE is
	// compatible with ordinary revision updates on unrelated games.
	// Callbacks also wait for the membership before taking the revision.
	var chatID int64
	err = tx.QueryRow(ctx, `SELECT chat_id FROM team WHERE id=$1 AND status='ACTIVE'
		FOR KEY SHARE`, g.TeamID).Scan(&chatID)
	if err != nil {
		return nil, lookup(err)
	}
	if !m.VerifiedForChat(chatID) {
		return nil, teams.ErrNotFound
	}
	var manager bool
	err = tx.QueryRow(ctx, `
		SELECT m.role IN ('CAPTAIN','ADMIN'), coalesce(current_captain(g, m), false)
		FROM team_member m JOIN game g ON g.team_id=m.team_id AND g.id=$4
		WHERE m.team_id=$1 AND m.id=$2 AND m.user_id=$3 AND m.active
		FOR SHARE OF m`, g.TeamID, g.memberID, cmd.Caller.userID, g.GameID).Scan(&manager, &assigned)
	if err != nil {
		return nil, lookup(err)
	}
	if a := cmd.Caller.session; a != nil {
		if err := a.RequireActive(ctx, tx, s.Access.Now); err != nil {
			return nil, err
		}
	}
	if manual && !assigned && !manager {
		return nil, teams.ErrRoleRequired
	}
	return g, nil
}

type outcome struct {
	Result    RosterResult
	Rejection Conflict `json:",omitempty"`
}

func (s Service) run(ctx context.Context, cmd Command, op string, body any, manual bool,
	apply func(pgx.Tx, *game) error) (RosterResult, error) {
	if !validID(cmd.Key) || !validID(cmd.GameID) {
		return RosterResult{}, ErrInvalid
	}
	// The only outbound membership check happens before opening a transaction.
	m, err := s.Access.RequireAccess(ctx, cmd.TeamID, cmd.Caller.userID, teams.Participate)
	if err != nil {
		return RosterResult{}, err
	}
	data, err := json.Marshal(body) // includes game, target registration and reason, never session data
	if err != nil {
		return RosterResult{}, err
	}
	hash := sha256.Sum256(data)
	for attempt := 1; ; attempt++ {
		var out outcome
		err = pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) error {
			g, err := s.lock(ctx, tx, cmd, m, manual)
			if err != nil {
				return err
			}
			tag, err := tx.Exec(ctx, `
				INSERT INTO command_result(user_id, team_id, operation, key, fingerprint)
				VALUES ($1,$2,$3,$4,$5) ON CONFLICT DO NOTHING`,
				cmd.Caller.userID, g.TeamID, op, cmd.Key, hash[:])
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 0 {
				var same bool
				err := tx.QueryRow(ctx, `
					SELECT fingerprint=$5, response FROM command_result
					WHERE user_id=$1 AND team_id=$2 AND operation=$3 AND key=$4`,
					cmd.Caller.userID, g.TeamID, op, cmd.Key, hash[:]).Scan(&same, &out)
				if err != nil {
					return err
				}
				if !same {
					return identity.ErrConflict
				}
				return nil
			}

			err = g.mutate(ctx, tx, cmd.Caller.userID, m, manual, apply)
			if err == nil {
				out.Result = g.RosterResult
			} else if !errors.As(err, &out.Rejection) {
				return err
			}
			// Business conflicts are decided before any write to the roster.
			// A retry of GAME_FULL must not join after a place opens up.
			_, err = tx.Exec(ctx, `
				UPDATE command_result SET response=$5
				WHERE user_id=$1 AND team_id=$2 AND operation=$3 AND key=$4`,
				cmd.Caller.userID, g.TeamID, op, cmd.Key, out)
			return err
		})
		if err == nil {
			if out.Rejection != "" {
				return RosterResult{}, out.Rejection
			}
			return out.Result, nil
		}
		var dbErr *pgconn.PgError
		if attempt == 3 || !errors.As(err, &dbErr) || (dbErr.Code != "40P01" && dbErr.Code != "40001") {
			return RosterResult{}, err
		}
	}
}

func (g *game) counts(ctx context.Context, tx pgx.Tx) error {
	return tx.QueryRow(ctx, `
		SELECT count(*) FILTER (WHERE status='MAIN'), count(*) FILTER (WHERE status='WAITLIST')
		FROM registration WHERE team_id=$1 AND game_id=$2 AND status IN ('MAIN','WAITLIST')`,
		g.TeamID, g.GameID).Scan(&g.Roster.MainCount, &g.Roster.WaitingCount)
}

func (g *game) mutate(ctx context.Context, tx pgx.Tx, userID string, m teams.Membership,
	manual bool, apply func(pgx.Tx, *game) error) error {
	// Use the database clock after acquiring the lock. now() is fixed at
	// transaction start and a queued writer may have waited past kickoff.
	var started bool
	if err := tx.QueryRow(ctx, "SELECT clock_timestamp() >= $1::timestamptz", g.startsAt).Scan(&started); err != nil {
		return err
	}
	if g.status != "PUBLISHED" || g.frozen || started {
		return ErrClosed
	}
	if err := g.counts(ctx, tx); err != nil {
		return err
	}
	before := g.Roster
	if err := apply(tx, g); err != nil {
		return err
	}
	if g.action != "" {
		if err := g.saveRoster(ctx, tx, userID, before); err != nil {
			return err
		}
		if err := g.refreshPin(ctx, tx, m); err != nil {
			return err
		}
	}
	return g.describe(ctx, tx, manual)
}
