package queue

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/LedLimon/quizzy/backend/internal/delivery"
	"github.com/LedLimon/quizzy/backend/internal/roster/availability"
)

type promotion struct {
	ID        string  `json:"registrationId"`
	Recipient *string `json:"memberId"` // member or guest's inviter, never the guest name
	Number    int64   `json:"promotionNumber"`
}

type offer struct {
	RegistrationID string `json:"registrationId"`
	ID             string `json:"offerId"`
}

// Allocate runs under the game lock with current counts. Existing offers
// survive a pause or reschedule and cannot turn into automatic promotions.
func (g *Game) Allocate(ctx context.Context, tx pgx.Tx) error {
	slots := availability.OfferSlots(g.BookingStatus, g.Roster.Capacity, g.Roster.MainCount)
	if slots == 0 || g.Status != "PUBLISHED" || g.Frozen {
		return nil
	}
	// A booking change or departure can make an existing hold actionable
	// even when there is no vacancy for a new offer.
	if g.held > 0 {
		if err := delivery.ResumeSeatOffers(ctx, tx, g.TeamID, g.GameID, slots); err != nil {
			return err
		}
	}
	free := slots - g.held
	if free <= 0 || g.Roster.WaitingCount == g.held {
		return nil
	}
	// Take one decision time for the whole batch, after waiting for locks.
	var now time.Time
	if err := tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&now); err != nil {
		return err
	}
	if !g.StartsAt.After(now) {
		return nil
	}
	const waiting = `
		WITH waiting AS (
			SELECT id FROM registration
			WHERE team_id=$1 AND game_id=$2 AND status='WAITLIST' AND seat_offer_id IS NULL
			ORDER BY queue_seq LIMIT $3
		)`
	if g.StartsAt.Sub(now) < 24*time.Hour {
		rows, err := tx.Query(ctx, waiting+`, offered AS (
			UPDATE registration r SET seat_offer_id=gen_random_uuid(), seat_offered_at=$4
			FROM waiting w WHERE r.id=w.id
			RETURNING r.id, r.seat_offer_id, r.queue_seq
		)
		SELECT id, seat_offer_id FROM offered ORDER BY queue_seq`, g.TeamID, g.GameID, free, now)
		if err != nil {
			return err
		}
		g.offered, err = pgx.CollectRows(rows, pgx.RowToStructByPos[offer])
		return err
	}
	return g.promote(ctx, tx, waiting, free, now)
}

// Retain the promotion number, but edit the invitation instead of sending
// a second mention when the seat was explicitly accepted.
func (g *Game) AcceptOffer(ctx context.Context, tx pgx.Tx, offerID string, now time.Time) error {
	const selected = `WITH waiting AS (
		SELECT id FROM registration WHERE team_id=$1 AND game_id=$2
			AND status='WAITLIST' AND seat_offer_id=$3
	)`
	if err := g.promote(ctx, tx, selected, offerID, now); err != nil {
		return err
	}
	if len(g.promoted) != 1 {
		return pgx.ErrNoRows
	}
	g.Registration = &Registration{ID: g.promoted[0].ID, Status: "MAIN"}
	g.Action = "OFFER_ACCEPTED"
	g.acceptedOffer = offerID
	return nil
}

func (g *Game) promote(ctx context.Context, tx pgx.Tx, waiting string, selection any, now time.Time) error {
	rows, err := tx.Query(ctx, waiting+`, promoted AS (
			UPDATE registration r SET status='MAIN', promoted_at=$4, seat_offer_id=NULL, original_offer_id=NULL, seat_offered_at=NULL,
				promotion_number=r.promotion_number+1
			FROM waiting w WHERE r.id=w.id
			RETURNING r.id, coalesce(r.member_id, r.invited_by) AS recipient, r.promotion_number, r.queue_seq
		)
		SELECT id, recipient, promotion_number FROM promoted ORDER BY queue_seq`, g.TeamID, g.GameID, selection, now)
	if err != nil {
		return err
	}
	g.promoted, err = pgx.CollectRows(rows, pgx.RowToStructByPos[promotion])
	return err
}

func (g *Game) SaveRoster(ctx context.Context, tx pgx.Tx, userID string, before Counts) error {
	if err := g.Counts(ctx, tx); err != nil {
		return err
	}
	if g.Registration != nil || g.Allocated() {
		g.RosterVersion++
	}
	_, err := tx.Exec(ctx, `
		UPDATE game SET next_seq=$3, roster_version=$4, capacity=$5, waitlist_enabled=$6,
			version=$7, updated_at=clock_timestamp() WHERE team_id=$1 AND id=$2`,
		g.TeamID, g.GameID, g.NextSeq, g.RosterVersion, g.Capacity, g.Waitlist, g.Version)
	if err != nil {
		return err
	}
	if err := g.Threshold(ctx, tx, before.MainCount, g.Minimum); err != nil {
		return err
	}
	changes := map[string]any{
		"before": before, "after": g.Roster, "rosterVersion": g.RosterVersion,
	}
	if g.Registration != nil {
		changes["registrationId"] = g.Registration.ID
		changes["status"] = g.Registration.Status
	} else {
		changes["version"], changes["capacity"], changes["waitlistEnabled"] = g.Version, g.Capacity, g.Waitlist
	}
	if g.Reason != "" {
		changes["reason"] = g.Reason
	}
	if g.OfferID != "" {
		changes["offerId"] = g.OfferID
	}
	if len(g.promoted) > 0 {
		changes["promoted"] = g.promoted
	}
	if len(g.offered) > 0 {
		changes["offered"] = g.offered
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO audit_log(team_id, actor_id, action, entity_type, entity_id, changes)
		VALUES ($1, $2, $3, 'GAME', $4, $5)`, g.TeamID, userID, g.Action, g.GameID, changes)
	if err != nil {
		return err
	}

	return g.EnqueueAllocations(ctx, tx)
}

func (g *Game) RefreshPin(ctx context.Context, tx pgx.Tx, chatID int64) error {
	// Allocate the revision under the team lock and route it to this
	// game's publication, even if another batch was published later.
	var revision int64
	var publicationID *string
	err := tx.QueryRow(ctx, `
		UPDATE team t SET schedule_revision=t.schedule_revision+1, updated_at=clock_timestamp()
		FROM game g WHERE t.id=$1 AND t.chat_id=$2 AND t.status='ACTIVE' AND g.team_id=t.id AND g.id=$3
		RETURNING t.schedule_revision, g.publication_id`, g.TeamID, chatID, g.GameID).Scan(&revision, &publicationID)
	if err != nil {
		return err
	}
	data, err := json.Marshal(map[string]any{"revision": revision, "reason": g.Action})
	if err != nil {
		return err
	}
	return (delivery.Queue{}).Enqueue(ctx, tx, delivery.Job{
		TeamID: g.TeamID, GameID: &g.GameID, PublicationID: publicationID, Kind: "REFRESH_PIN",
		DedupeKey: fmt.Sprintf("pin:%s:%d", g.TeamID, revision), Payload: data,
	})
}

func (g *Game) enqueue(ctx context.Context, tx pgx.Tx, kind, key string, payload any) error {
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	return (delivery.Queue{}).Enqueue(ctx, tx, delivery.Job{
		TeamID: g.TeamID, GameID: &g.GameID, Kind: kind, DedupeKey: key, Payload: data,
	})
}

func (g *Game) EnqueueAllocations(ctx context.Context, tx pgx.Tx) error {
	if len(g.offered) > 0 {
		if err := delivery.ReconcileSeatOffers(ctx, tx, g.TeamID, g.GameID); err != nil {
			return err
		}
	}
	for _, p := range g.promoted {
		event := struct {
			promotion
			OfferID string `json:"offerId,omitempty"`
		}{promotion: p}
		if g.Action == "OFFER_ACCEPTED" {
			event.OfferID = g.acceptedOffer
		}
		if err := g.enqueue(ctx, tx, "PROMOTED", delivery.PromotionKey(p.ID, p.Number), event); err != nil {
			return err
		}
	}
	return nil
}

// Compare only the two committed lineups. In particular a departure immediately
// filled from the waitlist cannot close and reopen the same booking task.
func (g *Game) Threshold(ctx context.Context, tx pgx.Tx, before, previousMinimum int) error {
	after := g.Roster.MainCount
	if before == after && previousMinimum == g.Minimum {
		return nil
	}
	updated, err := tx.Exec(ctx, `UPDATE captain_task SET
		data=data || jsonb_build_object('mainCount',$3::int,'minimum',$4::int),
		status=CASE WHEN $5 AND $3 >= $4 THEN 'DONE' ELSE status END,
		version=version+1,updated_at=clock_timestamp()
		WHERE team_id=$1 AND game_id=$2 AND kind IN ('CHECK_BOOKING','BOOKING_DEADLINE') AND status='OPEN'`,
		g.TeamID, g.GameID, after, min(g.Minimum, g.Roster.Capacity), g.BookingStatus == "CONFIRMED")
	if err != nil {
		return err
	}
	if g.BookingStatus != "NOT_REQUESTED" {
		// An open prebooking check already shows the new count.
		warn := g.Minimum-after > previousMinimum-before && (!g.Prebooked || updated.RowsAffected() == 0)
		return g.BookingTasks(ctx, tx, warn)
	}
	switch {
	case before < previousMinimum && after >= g.Minimum:
		var cycle int64
		err := tx.QueryRow(ctx, `UPDATE game SET threshold_cycle=threshold_cycle+1
			WHERE team_id=$1 AND id=$2 RETURNING threshold_cycle`, g.TeamID, g.GameID).Scan(&cycle)
		if err != nil {
			return err
		}
		return g.openTask(ctx, tx, "BOOK_NOW", fmt.Sprintf("book:%s:%d", g.GameID, cycle),
			map[string]any{"mainCount": after, "thresholdCycle": cycle})
	case before >= previousMinimum:
		_, err := tx.Exec(ctx, `
			UPDATE captain_task SET data=data || jsonb_build_object('mainCount', $3::int),
				status=CASE WHEN $3 < $4 THEN 'DISMISSED' ELSE 'OPEN' END,
				version=version+1, updated_at=clock_timestamp()
			WHERE team_id=$1 AND game_id=$2 AND kind='BOOK_NOW' AND status='OPEN'`,
			g.TeamID, g.GameID, after, g.Minimum)
		return err
	}
	return nil
}
