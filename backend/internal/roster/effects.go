package roster

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/LedLimon/quizzy/backend/internal/delivery"
	"github.com/LedLimon/quizzy/backend/internal/teams"
)

type promotion struct {
	ID        string  `json:"registrationId"`
	Recipient *string `json:"memberId"` // member or guest's inviter, never the guest name
}

// The game is already locked. Never skip a locked waiter or use a client's time.
func (g *game) promote(ctx context.Context, tx pgx.Tx) error {
	free := g.Roster.Capacity - g.Roster.MainCount
	if free <= 0 || g.Roster.WaitingCount == 0 || g.BookingStatus == "DECLINED" {
		return nil
	}
	rows, err := tx.Query(ctx, `
		WITH waiting AS (
			SELECT id FROM registration WHERE team_id=$1 AND game_id=$2 AND status='WAITLIST'
			ORDER BY queue_seq LIMIT $3
		), promoted AS (
			UPDATE registration r SET status='MAIN', promoted_at=clock_timestamp()
			FROM waiting w WHERE r.id=w.id
			RETURNING r.id, coalesce(r.member_id, r.invited_by) AS recipient, r.queue_seq
		)
		SELECT id, recipient FROM promoted ORDER BY queue_seq`, g.TeamID, g.GameID, free)
	if err != nil {
		return err
	}
	g.promoted, err = pgx.CollectRows(rows, pgx.RowToStructByPos[promotion])
	return err
}

func (g *game) saveRoster(ctx context.Context, tx pgx.Tx, userID string, before Counts) error {
	if err := g.counts(ctx, tx); err != nil {
		return err
	}
	if g.Registration != nil || len(g.promoted) > 0 {
		g.RosterVersion++
	}
	_, err := tx.Exec(ctx, `
		UPDATE game SET next_seq=$3, roster_version=$4, capacity=$5, waitlist_enabled=$6,
			version=$7, updated_at=clock_timestamp() WHERE team_id=$1 AND id=$2`,
		g.TeamID, g.GameID, g.nextSeq, g.RosterVersion, g.capacity, g.waitlist, g.version)
	if err != nil {
		return err
	}
	if err := g.threshold(ctx, tx, before.MainCount, g.minimum); err != nil {
		return err
	}
	changes := map[string]any{
		"before": before, "after": g.Roster, "rosterVersion": g.RosterVersion,
	}
	if g.Registration != nil {
		changes["registrationId"] = g.Registration.ID
		changes["status"] = g.Registration.Status
	} else {
		changes["version"], changes["capacity"], changes["waitlistEnabled"] = g.version, g.capacity, g.waitlist
	}
	if g.reason != "" {
		changes["reason"] = g.reason
	}
	if len(g.promoted) > 0 {
		changes["promoted"] = g.promoted
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO audit_log(team_id, actor_id, action, entity_type, entity_id, changes)
		VALUES ($1, $2, $3, 'GAME', $4, $5)`, g.TeamID, userID, g.action, g.GameID, changes)
	if err != nil {
		return err
	}

	return g.enqueuePromotions(ctx, tx)
}

func (g *game) refreshPin(ctx context.Context, tx pgx.Tx, m teams.Membership) error {
	var revision, chatID int64
	err := tx.QueryRow(ctx, `
		UPDATE team SET schedule_revision=schedule_revision+1, updated_at=clock_timestamp()
		WHERE id=$1 AND status='ACTIVE' RETURNING schedule_revision, chat_id`, g.TeamID).Scan(&revision, &chatID)
	if err != nil {
		return lookup(err)
	}
	if !m.VerifiedForChat(chatID) {
		return teams.ErrNotFound
	}
	return g.enqueue(ctx, tx, "REFRESH_PIN", fmt.Sprintf("pin:%s:%d", g.TeamID, revision),
		map[string]any{"revision": revision, "reason": g.action})
}

func (g *game) enqueue(ctx context.Context, tx pgx.Tx, kind, key string, payload any) error {
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	return (delivery.Queue{}).Enqueue(ctx, tx, delivery.Job{
		TeamID: g.TeamID, GameID: &g.GameID, Kind: kind, DedupeKey: key, Payload: data,
	})
}

func (g *game) enqueuePromotions(ctx context.Context, tx pgx.Tx) error {
	for _, p := range g.promoted {
		if err := g.enqueue(ctx, tx, "PROMOTED", "promoted:"+p.ID, p); err != nil {
			return err
		}
	}
	return nil
}

// Compare only the two committed lineups. In particular a departure immediately
// filled from the waitlist cannot close and reopen the same booking task.
func (g *game) threshold(ctx context.Context, tx pgx.Tx, before, previousMinimum int) error {
	after := g.Roster.MainCount
	if g.BookingStatus != "NOT_REQUESTED" || (before == after && previousMinimum == g.minimum) {
		return nil
	}
	switch {
	case before < previousMinimum && after >= g.minimum:
		_, err := tx.Exec(ctx, `
			WITH cycle AS (
				UPDATE game SET threshold_cycle=threshold_cycle+1 WHERE team_id=$1 AND id=$2
				RETURNING *
			)
			INSERT INTO captain_task(team_id, game_id, assignee_id, kind, reason_key, data)
			SELECT g.team_id, g.id, m.id, 'BOOK_NOW', 'book:' || g.id || ':' || g.threshold_cycle,
				jsonb_build_object('mainCount', $3::int) FROM cycle g
			LEFT JOIN team_member m ON m.team_id = g.team_id AND m.id = g.captain_id AND current_captain(g, m)`,
			g.TeamID, g.GameID, after)
		return err
	case before >= previousMinimum:
		_, err := tx.Exec(ctx, `
			UPDATE captain_task SET data=data || jsonb_build_object('mainCount', $3::int),
				status=CASE WHEN $3 < $4 THEN 'DISMISSED' ELSE 'OPEN' END,
				version=version+1, updated_at=clock_timestamp()
			WHERE team_id=$1 AND game_id=$2 AND kind='BOOK_NOW' AND status='OPEN'`,
			g.TeamID, g.GameID, after, g.minimum)
		return err
	}
	return nil
}
