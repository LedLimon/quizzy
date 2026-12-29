package teams

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// CallbackMember snapshots the membership before getChatMember. An intervening
// departure invalidates the response, even for a first contact without a row.
type CallbackMember struct {
	chatID, telegramID int64
	checked            time.Time
	candidate          setupCandidate
}

func PrepareCallback(ctx context.Context, pool *pgxpool.Pool, chatID, telegramID int64) (CallbackMember, error) {
	c, err := readCandidate(ctx, pool, chatID, telegramID)
	return CallbackMember{chatID: chatID, telegramID: telegramID, checked: time.Now(), candidate: c}, err
}

// Apply runs under LockChat after the team, game and current message have been
// matched. An inactive account still requires a fresh login through the team link.
func (c CallbackMember) Apply(ctx context.Context, tx pgx.Tx, teamID string, present bool, name string) (Membership, string, error) {
	m := Membership{TeamID: teamID, chatID: c.chatID}
	var userID string
	if !present {
		var err error
		if c.candidate.memberID != nil {
			// The callback already retries its savepoint on lock_not_available.
			err = deactivateMember(ctx, tx, c.chatID, *c.candidate.memberID, c.candidate.version, c.checked, true)
		} else {
			err = absentOnFirstContact(ctx, tx, c.chatID, c.telegramID, c.checked)
		}
		if err != nil {
			return m, "", err
		}
		return m, "", ErrNotFound
	}
	if c.candidate.memberID == nil {
		current, err := readCandidate(ctx, tx, c.chatID, c.telegramID)
		if err != nil {
			return m, "", err
		}
		switch {
		case current.memberID != nil && current.version == 1 && !current.hasEvent:
			// A concurrent first press already established this membership.
			c.candidate = current
		case current.memberID != nil || current.version != c.candidate.version || name == "":
			return m, "", ErrNotFound
		}
	}
	if c.candidate.memberID != nil {
		err := tx.QueryRow(ctx, `
			UPDATE team_member m SET discovered=false, verified_at=greatest(verified_at,$4), updated_at=now()
			FROM app_user u WHERE m.id=$1 AND m.team_id=$2 AND m.version=$3 AND m.active
				AND u.id=m.user_id AND u.telegram_user_id=$5 RETURNING m.id,m.user_id`,
			*c.candidate.memberID, teamID, c.candidate.version, c.checked, c.telegramID).Scan(&m.MemberID, &userID)
		return m, userID, lookupError(err)
	}
	// Do not change a player's existing profile or give them a chat role.
	_, err := tx.Exec(ctx, `INSERT INTO app_user(telegram_user_id,name) VALUES ($1,$2)
		ON CONFLICT (telegram_user_id) DO NOTHING`, c.telegramID, name)
	if err != nil {
		return m, "", err
	}
	err = tx.QueryRow(ctx, `
		INSERT INTO team_member(team_id,user_id,display_name,verified_at,joined_at)
		SELECT $1,id,$3,$4,$4 FROM app_user WHERE telegram_user_id=$2
		ON CONFLICT (team_id,user_id) DO NOTHING RETURNING id,user_id`,
		teamID, c.telegramID, name, c.checked).Scan(&m.MemberID, &userID)
	return m, userID, lookupError(err)
}
