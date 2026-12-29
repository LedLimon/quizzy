package roster

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/LedLimon/quizzy/backend/internal/teams"
)

type SeatOffer struct {
	OfferID         string    `json:"offerId"`
	RegistrationID  string    `json:"registrationId"`
	OfferedAt       time.Time `json:"offeredAt"`
	GuestName       *string   `json:"guestName"`
	ResponsibleID   *string   `json:"responsibleId"`
	ResponsibleName *string   `json:"responsibleName"`
	CanRespond      bool      `json:"canRespond"`
	CanAccept       bool      `json:"canAccept"`
	CanPass         bool      `json:"canPass"`
}

type OfferCommand struct {
	Command
	OfferID string
}

type AnswerCommand struct {
	OfferCommand
	Answer string
}

func (s Service) SeatOffers(ctx context.Context, cmd Command) ([]SeatOffer, error) {
	if !validID(cmd.GameID) {
		return nil, ErrInvalid
	}
	m, err := s.Access.RequireAccess(ctx, cmd.TeamID, cmd.Caller.userID, teams.Participate)
	if err != nil {
		return nil, err
	}
	items := []SeatOffer{}
	err = pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) error {
		g, err := s.lock(ctx, tx, cmd, m, false)
		if err != nil {
			return err
		}
		if g.Status == "DRAFT" {
			return teams.ErrNotFound
		}
		if open, err := g.Open(ctx, tx); err != nil || !open {
			return err
		}
		if err := g.Counts(ctx, tx); err != nil {
			return err
		}
		items, err = g.readOffers(ctx, tx, nil)
		return err
	})
	return items, err
}

// Resolve the recipient at read/decision time. A vacant captaincy or an
// inactive inviter never grants a different manager the right to answer.
func (g *game) readOffers(ctx context.Context, tx pgx.Tx, target *string) ([]SeatOffer, error) {
	query := `
		SELECT r.seat_offer_id, r.id, r.seat_offered_at, r.guest_name, m.id, m.display_name,
			(SELECT count(*) FROM registration earlier WHERE earlier.game_id=r.game_id
				AND earlier.team_id=r.team_id AND earlier.seat_offer_id IS NOT NULL AND earlier.queue_seq<r.queue_seq)
		FROM registration r
		JOIN game g ON g.team_id=r.team_id AND g.id=r.game_id
		LEFT JOIN team_member m ON m.team_id=r.team_id AND m.active
			AND m.id=coalesce(r.member_id,r.invited_by,g.captain_id)
			AND (r.member_id IS NOT NULL OR r.invited_by IS NOT NULL OR current_captain(g,m))
		WHERE r.team_id=$1 AND r.game_id=$2 AND r.status='WAITLIST' AND r.seat_offer_id IS NOT NULL`
	args := []any{g.TeamID, g.GameID}
	if target != nil {
		query += " AND r.seat_offer_id=$3 FOR UPDATE OF r"
		args = append(args, *target)
	} else {
		query += " AND ($3 OR m.id=$4) ORDER BY r.queue_seq"
		args = append(args, g.canManage, g.memberID)
	}
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (SeatOffer, error) {
		var o SeatOffer
		var earlier int
		err := row.Scan(&o.OfferID, &o.RegistrationID, &o.OfferedAt, &o.GuestName, &o.ResponsibleID, &o.ResponsibleName, &earlier)
		o.CanPass = g.canManage
		o.CanRespond = o.ResponsibleID != nil && *o.ResponsibleID == g.memberID
		// If the venue reduced its limit, reserve the remaining seats in FIFO
		// order even if a later recipient answers first.
		o.CanAccept = o.CanRespond && g.BookingStatus != "DECLINED" && g.Roster.MainCount+earlier < g.Roster.Capacity
		return o, err
	})
}

func (s Service) AnswerOffer(ctx context.Context, cmd AnswerCommand) (RosterResult, error) {
	if !validID(cmd.OfferID) || (cmd.Answer != "ACCEPT" && cmd.Answer != "DECLINE") {
		return RosterResult{}, ErrInvalid
	}
	return s.run(ctx, cmd.Command, "answerSeatOffer", cmd, false, func(tx pgx.Tx, g *game) error {
		return g.resolveOffer(ctx, tx, cmd.OfferID, cmd.Answer)
	})
}

func (s Service) PassOffer(ctx context.Context, cmd OfferCommand) (RosterResult, error) {
	if !validID(cmd.OfferID) {
		return RosterResult{}, ErrInvalid
	}
	return s.run(ctx, cmd.Command, "passSeatOffer", cmd, true, func(tx pgx.Tx, g *game) error {
		return g.resolveOffer(ctx, tx, cmd.OfferID, "PASS")
	})
}

func (g *game) resolveOffer(ctx context.Context, tx pgx.Tx, id, decision string) error {
	offers, err := g.readOffers(ctx, tx, &id)
	if err != nil {
		return err
	}
	if len(offers) == 0 {
		return ErrStaleOffer
	}
	offer := offers[0]
	if decision != "PASS" && !offer.CanRespond {
		return teams.ErrRoleRequired
	}
	var now time.Time
	if err := tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&now); err != nil {
		return err
	}
	if !g.StartsAt.After(now) {
		return ErrClosed
	}
	g.OfferID = offer.OfferID
	if decision == "ACCEPT" {
		if !offer.CanAccept {
			return ErrClosed
		}
		return g.AcceptOffer(ctx, tx, offer.OfferID, now)
	}
	reason := "OFFER_DECLINED"
	if decision == "PASS" {
		reason = "OFFER_PASSED"
	}
	return g.Remove(ctx, tx, offer.RegistrationID, "WAITLIST", reason)
}
