package roster

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/LedLimon/quizzy/backend/internal/teams"
)

var ErrNotRegistered = errors.New("no active registration")

type CallbackChange struct {
	RosterResult
	JoinedMain bool
}

// ApplyOfferCallback commits the same decision as AnswerOffer together
// with the inbox answer. Telegram cannot invoke a captain's PASS action.
func (s Service) ApplyOfferCallback(ctx context.Context, tx pgx.Tx, m teams.Membership, userID, gameID, offerID string,
	accept bool) (RosterResult, error) {
	cmd := Command{Caller: Callback(userID), TeamID: m.TeamID, GameID: gameID}
	g, err := s.lock(ctx, tx, cmd, m, false)
	if err != nil {
		return RosterResult{}, err
	}
	decision := "DECLINE"
	if accept {
		decision = "ACCEPT"
	}
	err = g.mutate(ctx, tx, userID, false, func(tx pgx.Tx, g *game) error {
		return g.resolveOffer(ctx, tx, offerID, decision)
	})
	return g.RosterResult, err
}

// ApplyCallback shares the inbox transaction. Its unique update ID and lease
// replace the HTTP command key. The caller has matched the locked game to
// the current message and verified Telegram membership. lock still enforces
// active membership in this team and the verified chat binding.
func (s Service) ApplyCallback(ctx context.Context, tx pgx.Tx, m teams.Membership, userID, gameID string,
	leave bool, received time.Time) (CallbackChange, error) {
	cmd := Command{Caller: Callback(userID), TeamID: m.TeamID, GameID: gameID}
	g, err := s.lock(ctx, tx, cmd, m, false)
	if err != nil {
		return CallbackChange{}, err
	}
	err = g.mutate(ctx, tx, userID, false, func(tx pgx.Tx, g *game) error {
		if !leave {
			return g.join(ctx, tx, nil, false)
		}
		// A delayed leave from a shared button must never remove a subsequent signup.
		var id, status string
		var current bool
		err := tx.QueryRow(ctx, `
			SELECT id, status, joined_at <= $4 FROM registration
			WHERE team_id=$1 AND game_id=$2 AND member_id=$3 AND status IN ('MAIN','WAITLIST')
			FOR UPDATE`, g.TeamID, g.GameID, g.memberID, received).Scan(&id, &status, &current)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotRegistered
		}
		if err != nil {
			return err
		}
		if !current {
			return ErrStale
		}
		return g.leaveLocked(ctx, tx, LeaveCommand{RegistrationID: id}, status)
	})
	return CallbackChange{RosterResult: g.RosterResult,
		JoinedMain: err == nil && g.Action == "REGISTRATION_JOINED" && g.Registration.Status == "MAIN"}, err
}
