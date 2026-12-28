package queue

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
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

	var changed *Game
	for _, id := range ids {
		g, err := Lock(ctx, tx, teamID, id)
		if err != nil {
			return err
		}
		// Re-read after the game lock. A delayed departure must preserve any
		// new assignment and signup made after verified re-entry.
		var lost bool
		var registration, status *string
		err = tx.QueryRow(ctx, `
			SELECT g.captain_id IS NOT DISTINCT FROM m.id AND current_captain(g,m) IS NOT TRUE, r.id,r.status
			FROM game g JOIN team_member m ON m.team_id=g.team_id
			LEFT JOIN registration r ON r.team_id=g.team_id AND r.game_id=g.id AND r.member_id=m.id
				AND r.status IN ('MAIN','WAITLIST') AND (NOT m.active OR r.joined_at<$4)
			WHERE g.team_id=$1 AND g.id=$2 AND m.id=$3`, teamID, id, memberID, registrationCutoff).Scan(&lost, &registration, &status)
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
			changed = &g
		}
		if lost {
			if err := g.vacate(ctx, tx, userID, memberID); err != nil {
				return err
			}
			changed = &g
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
	}
	if changed != nil {
		return changed.RefreshPin(ctx, tx, chatID)
	}
	return nil
}

func (g *Game) vacate(ctx context.Context, tx pgx.Tx, userID, memberID string) error {
	g.Action = "CAPTAIN_LEFT"
	err := tx.QueryRow(ctx, `
		UPDATE game SET captain_id=NULL,captain_member_version=0,captain_assigned_at=NULL,
			version=version+1,updated_at=clock_timestamp() WHERE team_id=$1 AND id=$2 AND captain_id=$3
		RETURNING version`, g.TeamID, g.GameID, memberID).Scan(&g.Version)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO audit_log(team_id,actor_id,action,entity_type,entity_id,changes)
		VALUES ($1,$2,'CAPTAIN_LEFT','GAME',$3,$4)`, g.TeamID, userID, g.GameID,
		map[string]any{"previousCaptainId": memberID, "version": g.Version})
	if err != nil {
		return err
	}
	return g.openTask(ctx, tx, "NO_CAPTAIN", fmt.Sprintf("no-captain:%s:%d", g.GameID, g.Version),
		map[string]any{"urgent": true, "message": "Капитан вышел из чата. Назначь нового капитана игры"})
}
