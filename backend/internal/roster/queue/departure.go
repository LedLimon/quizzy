package queue

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/LedLimon/quizzy/backend/internal/delivery"
)

// A vacant game remains actionable even if the last admin also left. In
// that case assignee_id stays NULL until /setup restores administration.
const fallbackAdmin = `(SELECT a.id FROM team_member a
	WHERE a.team_id=g.team_id AND a.active AND a.role='ADMIN' ORDER BY a.id LIMIT 1 FOR SHARE)`

// Depart runs in the transaction that revoked the membership. A roster
// writer can hold a game while waiting for this member. Never wait for
// that game (or the team's revision) here: the caller releases the member
// and retries the whole transition on lock_not_available.
func Depart(ctx context.Context, tx pgx.Tx, memberID string, registrationCutoff time.Time) error {
	rows, err := tx.Query(ctx, `
		SELECT g.id FROM team_member m JOIN game g ON g.team_id=m.team_id
		WHERE m.id=$1 AND g.status='PUBLISHED' AND g.roster_frozen_at IS NULL
			AND g.starts_at>clock_timestamp() AND (
				(g.captain_id=m.id AND current_captain(g,m) IS NOT TRUE)
				OR EXISTS (SELECT FROM registration r WHERE r.team_id=g.team_id AND r.game_id=g.id
					AND r.member_id=m.id AND r.status IN ('MAIN','WAITLIST'))
				OR EXISTS (SELECT FROM captain_task c WHERE c.team_id=g.team_id AND c.game_id=g.id
					AND c.assignee_id=m.id AND c.status='OPEN'))
		ORDER BY g.id FOR UPDATE OF g NOWAIT`, memberID)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(ids) == 0 {
		return err
	}
	var teamID, userID string
	var chatID int64
	err = tx.QueryRow(ctx, `
		SELECT t.id,t.chat_id,m.user_id FROM team_member m JOIN team t ON t.id=m.team_id
		WHERE m.id=$1 AND t.status='ACTIVE' FOR NO KEY UPDATE OF t NOWAIT`, memberID).Scan(&teamID, &chatID, &userID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}

	for _, id := range ids {
		g, err := Lock(ctx, tx, teamID, id)
		if err != nil {
			return err
		}
		// Re-read after the game lock. A delayed departure must preserve any
		// new assignment and signup made after verified re-entry.
		var lost bool
		var registration, status *string
		var position int64
		err = tx.QueryRow(ctx, `
			SELECT g.captain_id IS NOT DISTINCT FROM m.id AND current_captain(g,m) IS NOT TRUE, r.id,r.status,
				CASE WHEN r.status='MAIN' THEN r.queue_seq ELSE 0 END
			FROM game g JOIN team_member m ON m.team_id=g.team_id
			LEFT JOIN registration r ON r.team_id=g.team_id AND r.game_id=g.id AND r.member_id=m.id
				AND r.status IN ('MAIN','WAITLIST') AND (NOT m.active OR r.joined_at<$4)
			WHERE g.team_id=$1 AND g.id=$2 AND m.id=$3`, teamID, id, memberID, registrationCutoff).
			Scan(&lost, &registration, &status, &position)
		if err != nil {
			return err
		}
		open, err := g.Open(ctx, tx)
		if err != nil {
			return err
		}
		if !open {
			continue
		}
		// Choose from the original lineup. Remove can promote a waiter, and
		// any booking task it creates must already see the new captain.
		if lost {
			if err := g.replaceCaptain(ctx, tx, userID, memberID, position); err != nil {
				return err
			}
		}
		if registration != nil {
			if err := g.Counts(ctx, tx); err != nil {
				return err
			}
			before := g.Roster
			if err := g.Remove(ctx, tx, *registration, *status, "CHAT_LEFT"); err != nil {
				return err
			}
			if err := g.SaveRoster(ctx, tx, userID, before); err != nil {
				return err
			}
		}
		// Also cover the departure of an interim administrator.
		_, err = tx.Exec(ctx, `
			WITH vacancy AS (
				SELECT `+fallbackAdmin+` AS admin FROM game g
				WHERE g.team_id=$1 AND g.id=$2 AND g.captain_id IS NULL
			)
			UPDATE captain_task c SET assignee_id=v.admin,version=c.version+1,updated_at=clock_timestamp()
			FROM vacancy v WHERE c.team_id=$1 AND c.game_id=$2 AND c.status='OPEN'
				AND c.assignee_id IS DISTINCT FROM v.admin`, teamID, id)
		if err != nil {
			return err
		}
		if lost {
			g.Action = "CAPTAIN_LEFT"
		}
		if lost || registration != nil {
			if err := g.RefreshPin(ctx, tx, chatID); err != nil {
				return err
			}
		}
	}
	return nil
}

func (g *Game) replaceCaptain(ctx context.Context, tx pgx.Tx, userID, memberID string, position int64) error {
	// Prefer positions after the captain, then wrap. A non-player starts
	// at zero. NOWAIT lets the caller retry without skipping a locked player.
	var next *string
	var version int64
	err := tx.QueryRow(ctx, `
		SELECT m.id,m.version FROM registration r
		JOIN team_member m ON m.team_id=r.team_id AND m.id=r.member_id
		WHERE r.team_id=$1 AND r.game_id=$2 AND r.status='MAIN' AND m.active AND m.id<>$3
		ORDER BY r.queue_seq <= $4, r.queue_seq LIMIT 1 FOR SHARE OF m NOWAIT`,
		g.TeamID, g.GameID, memberID, position).Scan(&next, &version)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	err = tx.QueryRow(ctx, `
		UPDATE game SET captain_id=$4,captain_member_version=$5,
			captain_assigned_at=CASE WHEN $4::uuid IS NOT NULL THEN clock_timestamp() END,
			version=version+1,updated_at=clock_timestamp() WHERE team_id=$1 AND id=$2 AND captain_id=$3
		RETURNING version`, g.TeamID, g.GameID, memberID, next, version).Scan(&g.Version)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO audit_log(team_id,actor_id,action,entity_type,entity_id,changes)
		VALUES ($1,$2,'CAPTAIN_LEFT','GAME',$3,$4)`, g.TeamID, userID, g.GameID,
		map[string]any{"previousCaptainId": memberID, "captainId": next, "version": g.Version})
	if err != nil {
		return err
	}
	if next != nil {
		return AssignCaptainTasks(ctx, tx, g.TeamID, g.GameID, *next)
	}
	// Retire the former captain's buttons even during a vacancy. A later
	// appointment must not revive them, even if the same person returns.
	if err := delivery.ReconcileSeatOffers(ctx, tx, g.TeamID, g.GameID); err != nil {
		return err
	}
	return g.openTask(ctx, tx, "NO_CAPTAIN", fmt.Sprintf("no-captain:%s:%d", g.GameID, g.Version),
		map[string]any{"urgent": true, "message": "Капитан вышел из чата. Назначь нового капитана игры"})
}

// AssignCaptainTasks runs under the game lock for manual and automatic
// transfers, including work routed to an administrator during a vacancy.
func AssignCaptainTasks(ctx context.Context, tx pgx.Tx, teamID, gameID, captainID string) error {
	_, err := tx.Exec(ctx, `
		UPDATE captain_task SET
			assignee_id = CASE WHEN kind='NO_CAPTAIN' THEN assignee_id ELSE $3 END,
			status = CASE WHEN kind='NO_CAPTAIN' THEN 'DONE' ELSE 'OPEN' END,
			updated_at = clock_timestamp(), version = version + 1
		WHERE team_id = $1 AND game_id = $2 AND status = 'OPEN'`,
		teamID, gameID, captainID)
	if err != nil {
		return err
	}
	return delivery.ReconcileSeatOffers(ctx, tx, teamID, gameID)
}
