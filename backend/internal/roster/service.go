// Package roster serializes registrations, capacity changes and promotions
// on the row of the game they affect.
package roster

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/LedLimon/quizzy/backend/internal/identity"
	"github.com/LedLimon/quizzy/backend/internal/roster/queue"
	"github.com/LedLimon/quizzy/backend/internal/teams"
)

type Service struct {
	DB interface {
		Begin(context.Context) (pgx.Tx, error)
	}
	Access teams.Access
}

// Caller comes from the authenticated transport, never from request JSON.
type Caller struct {
	userID  string
	session *identity.Actor
}

func Session(a identity.Actor) Caller { return Caller{userID: a.UserID, session: &a} }

// Callback takes the internal user ID resolved from a verified Telegram update.
func Callback(userID string) Caller { return Caller{userID: userID} }

type Command struct {
	Caller Caller `json:"-"`
	TeamID string
	GameID string
	Key    string `json:"-"`
	Target string `json:",omitempty"` // Include the HTTP path and raw query in the fingerprint.
}

type JoinCommand struct {
	Command
	Add *Addition // nil for self-service
}

type Addition struct {
	MemberID  string
	GuestName string
	InvitedBy string
}

type LeaveCommand struct {
	Command
	RegistrationID          string
	Reason                  string // empty only for self-service
	ExpectedStatus          string `json:",omitempty"`
	ExpectedWarnBeforeLeave bool   `json:",omitempty"`
}

type LimitsCommand struct {
	Command
	ExpectedVersion int64
	Capacity        int
	WaitlistEnabled bool
}

type Registration = queue.Registration
type Counts = queue.Counts
type RosterResult = queue.RosterResult

var ErrInvalid = errors.New("invalid roster command")

type Conflict string

func (c Conflict) Error() string { return string(c) }

const (
	ErrClosed               Conflict = "SIGNUP_CLOSED"
	ErrLeaveRequiresCaptain Conflict = "LEAVE_REQUIRES_CAPTAIN"
	ErrFull                 Conflict = "GAME_FULL"
	ErrStale                Conflict = "STALE_REGISTRATION"
	ErrStaleOffer           Conflict = "STALE_OFFER"
	ErrVersion              Conflict = "VERSION_CONFLICT"
	ErrCapacity             Conflict = "CAPACITY_BELOW_ROSTER"
	ErrWaitlistNotEmpty     Conflict = "WAITLIST_NOT_EMPTY"
)

const LeaveRequiresCaptainMessage = "До игры час или меньше. Чтобы выписаться, напиши капитану"

// CanLeave applies to the player's own registration in an open game.
func CanLeave(status string, untilStart time.Duration) bool {
	switch status {
	case "MAIN":
		return untilStart > time.Hour
	case "WAITLIST":
		return untilStart > 0
	default:
		return false
	}
}

func validID(s string) bool { return len(s) == 36 && uuid.Validate(s) == nil }

func (s Service) Join(ctx context.Context, cmd JoinCommand) (RosterResult, error) {
	op := "joinGame"
	if a := cmd.Add; a != nil {
		op = "addRegistration"
		if a.MemberID != "" {
			if !validID(a.MemberID) || a.GuestName != "" || a.InvitedBy != "" {
				return RosterResult{}, ErrInvalid
			}
		} else if strings.TrimSpace(a.GuestName) == "" || strings.ContainsRune(a.GuestName, 0) || a.InvitedBy != "" && !validID(a.InvitedBy) {
			return RosterResult{}, ErrInvalid
		}
	}
	return s.run(ctx, cmd.Command, op, cmd, cmd.Add != nil, func(tx pgx.Tx, g *game) error {
		return g.join(ctx, tx, cmd.Add, false)
	})
}

func (g *game) join(ctx context.Context, tx pgx.Tx, add *Addition, preview bool) error {
	if g.BookingStatus == "DECLINED" || g.Roster.MainCount > g.Roster.Capacity {
		return ErrClosed
	}
	member, guest, inviter := g.memberID, "", ""
	if add != nil {
		member, guest, inviter = add.MemberID, strings.TrimSpace(add.GuestName), add.InvitedBy
		if target := cmp.Or(member, inviter); target != "" {
			var active string
			err := tx.QueryRow(ctx, `
				SELECT id FROM team_member WHERE team_id=$1 AND id=$2 AND active FOR SHARE`,
				g.TeamID, target).Scan(&active)
			if err != nil {
				return lookup(err)
			}
			// A role change can hold the target membership beyond kickoff.
			if err := g.requireOpen(ctx, tx); err != nil {
				return err
			}
		}
	}

	r := &Registration{}
	g.Registration = r
	if member != "" {
		err := tx.QueryRow(ctx, `
			SELECT id, status FROM registration
			WHERE team_id=$1 AND game_id=$2 AND member_id=$3 AND status IN ('MAIN','WAITLIST')`,
			g.TeamID, g.GameID, member).Scan(&r.ID, &r.Status)
		if err == nil {
			return nil // a new key for an existing member does not move them
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
	}

	// Every earlier waiter has a claim, including each held seat exactly once.
	r.Status = "MAIN"
	if g.Roster.MainCount+g.Roster.WaitingCount >= g.Roster.Capacity {
		if !g.Waitlist {
			return ErrFull
		}
		r.Status = "WAITLIST"
	}
	if preview {
		return nil
	}
	if err := g.Allocate(ctx, tx); err != nil {
		return err
	}
	g.Action = "REGISTRATION_JOINED"
	err := tx.QueryRow(ctx, `
		INSERT INTO registration(team_id, game_id, member_id, guest_name, invited_by, added_by, status, queue_seq)
		VALUES ($1, $2, nullif($3,'')::uuid, nullif($4,''), nullif($5,'')::uuid, $6, $7, $8)
		RETURNING id`, g.TeamID, g.GameID, member, guest, inviter, g.memberID, r.Status, g.NextSeq).Scan(&r.ID)
	g.NextSeq++
	return err
}

func (s Service) Leave(ctx context.Context, cmd LeaveCommand) (RosterResult, error) {
	if !validID(cmd.RegistrationID) {
		return RosterResult{}, ErrInvalid
	}
	op := "leaveGame"
	switch cmd.Reason {
	case "":
		// The Mini App always sends both expectations. A direct bot callback
		// without a card can still target a registration by ID alone.
		directCallback := cmd.Caller.session == nil && cmd.ExpectedStatus == "" && !cmd.ExpectedWarnBeforeLeave
		if !directCallback && cmd.ExpectedStatus != "MAIN" && cmd.ExpectedStatus != "WAITLIST" {
			return RosterResult{}, ErrInvalid
		}
	case "BY_REQUEST", "SEAT_CONFLICT", "DUPLICATE", "OTHER":
		op = "removeRegistration"
	default:
		return RosterResult{}, ErrInvalid
	}
	return s.run(ctx, cmd.Command, op, cmd, cmd.Reason != "", func(tx pgx.Tx, g *game) error {
		var status string
		err := tx.QueryRow(ctx, `
			SELECT status FROM registration WHERE team_id=$1 AND game_id=$2 AND id=$3
				AND ($4 OR member_id=$5) FOR UPDATE`,
			g.TeamID, g.GameID, cmd.RegistrationID, cmd.Reason != "", g.memberID).Scan(&status)
		if err != nil {
			return lookup(err)
		}
		return g.leaveLocked(ctx, tx, cmd, status)
	})
}

// Both transports hold the game and registration locks. A wait for either
// row can cross the cutoff or kickoff, even for an earlier confirmation.
func (g *game) leaveLocked(ctx context.Context, tx pgx.Tx, cmd LeaveCommand, status string) error {
	manual := cmd.Reason != ""
	if status == "LEFT" || !manual && cmd.ExpectedStatus != "" && status != cmd.ExpectedStatus {
		return ErrStale
	}
	var now time.Time
	if err := tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&now); err != nil {
		return err
	}
	if !g.StartsAt.After(now) {
		return ErrClosed
	}
	if !manual {
		if !CanLeave(status, g.StartsAt.Sub(now)) {
			return ErrLeaveRequiresCaptain
		}
		warn := status == "MAIN" && g.BookingStatus == "CONFIRMED"
		if cmd.ExpectedStatus != "" && warn != cmd.ExpectedWarnBeforeLeave {
			return ErrStale
		}
	}
	return g.Remove(ctx, tx, cmd.RegistrationID, status, cmd.Reason)
}

func (s Service) ChangeLimits(ctx context.Context, cmd LimitsCommand) (RosterResult, error) {
	if cmd.ExpectedVersion < 1 || cmd.Capacity < 1 || cmd.Capacity > math.MaxInt32 {
		return RosterResult{}, ErrInvalid
	}
	return s.run(ctx, cmd.Command, "changeLimits", cmd, true, func(tx pgx.Tx, g *game) error {
		switch {
		case g.Version != cmd.ExpectedVersion:
			return ErrVersion
		case cmd.Capacity < g.OccupiedSeats():
			return ErrCapacity
		case cmd.Capacity < g.Minimum || g.OrganizerLimit != nil && cmd.Capacity > *g.OrganizerLimit:
			return ErrInvalid
		case !cmd.WaitlistEnabled && g.Roster.WaitingCount > 0:
			return ErrWaitlistNotEmpty
		case g.Capacity == cmd.Capacity && g.Waitlist == cmd.WaitlistEnabled:
			return nil
		}
		g.Action = "GAME_LIMITS_CHANGED"
		g.Capacity, g.Waitlist = cmd.Capacity, cmd.WaitlistEnabled
		g.Version++
		g.Roster.Capacity = g.EffectiveCapacity()
		return g.Allocate(ctx, tx)
	})
}

func (g *game) describe(ctx context.Context, tx pgx.Tx, manual bool) error {
	r := g.Registration
	switch {
	case r == nil:
		g.Message = "Лимиты сохранены"
	case r.Status == "LEFT":
		g.Message = "Ты выписался"
		if manual {
			g.Message = "Запись снята"
		}
		if g.Reason == "OFFER_DECLINED" {
			g.Message = "Приглашение отклонено"
		} else if g.Reason == "OFFER_PASSED" {
			g.Message = "Приглашение закрыто"
		}
		if g.PromotionCount() > 0 {
			g.Message += ". Место перешло первому из резерва"
		} else if g.Allocated() {
			g.Message += ". Место предложено следующему в резерве"
		}
	case r.Status == "WAITLIST":
		var position int
		err := tx.QueryRow(ctx, `
			SELECT 1 + count(*) FROM registration
			WHERE game_id=$1 AND status='WAITLIST'
				AND queue_seq < (SELECT queue_seq FROM registration WHERE game_id=$1 AND id=$2)`,
			g.GameID, r.ID).Scan(&position)
		if err != nil {
			return err
		}
		r.Position = &position
		switch {
		case manual:
			g.Message = fmt.Sprintf("В резерве №%d", position)
		case g.Action == "":
			g.Message = fmt.Sprintf("Ты уже в резерве №%d", position)
		default:
			g.Message = fmt.Sprintf("Места закончились. Ты в резерве №%d", position)
		}
	case g.Action == "OFFER_ACCEPTED":
		g.Message = "Место подтверждено"
	case manual:
		g.Message = "В составе"
	case g.Action == "":
		g.Message = "Ты уже в составе"
	default:
		g.Message = fmt.Sprintf("Ты в составе, место %d из %d", g.Roster.MainCount, g.Roster.Capacity)
	}
	return nil
}
