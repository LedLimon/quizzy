package games

import (
	"context"
	"errors"
	"math"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/LedLimon/quizzy/backend/internal/booking"
	"github.com/LedLimon/quizzy/backend/internal/catalog"
	"github.com/LedLimon/quizzy/backend/internal/identity"
	"github.com/LedLimon/quizzy/backend/internal/teams"
)

func (a actor) bookingActor() booking.Actor {
	return booking.Actor{TeamID: a.teamID, MemberID: a.memberID, UserID: a.userID, TeamWide: a.canManageTeam}
}

// Use the same game lock, session recheck, idempotency and detail snapshot
// as EditGame. A concurrent Join cannot slip between reopening and promotion.
func (s Service) SetBooking(ctx context.Context, teamID, gameID string, caller identity.Actor, cmd Command) (Detail, error) {
	if !validID(gameID) {
		return Detail{}, teams.ErrNotFound
	}
	var result Detail
	err := s.withActor(ctx, teamID, caller, teams.Participate, gameTx{writeIDs: []string{gameID}}, func(tx pgx.Tx, a actor) error {
		d, err := readDraft(ctx, tx, a.teamID, gameID)
		if err != nil {
			return err
		}
		if !a.manages(d) {
			return teams.ErrRoleRequired
		}
		result, err = runCommand(ctx, tx, a, "setBooking", cmd, func(body []byte) (Detail, error) {
			now := s.Access.Now()
			if d.Status != "PUBLISHED" || d.Frozen || !d.StartsAt.After(now) {
				return Detail{}, ErrState
			}
			change, err := parseBooking(body, d)
			if err != nil {
				return Detail{}, err
			}
			if err := booking.Set(ctx, tx, a.bookingActor(), d.ID, change, now); err != nil {
				return Detail{}, err
			}
			declined := change.Status == "DECLINED" && d.BookingStatus != "DECLINED"
			d, err := readDraft(ctx, tx, a.teamID, gameID)
			if err != nil {
				return Detail{}, err
			}
			if declined {
				if err := d.notifyDecline(ctx, tx, now); err != nil {
					return Detail{}, err
				}
			}
			if err := d.loadCaptain(ctx, tx, false); err != nil {
				return Detail{}, err
			}
			if err := queueGameUpdate(ctx, tx, a, d.ID, "edit", d.ID+":"+strconv.FormatInt(d.Version, 10)); err != nil {
				return Detail{}, err
			}
			return d.managedDetail(ctx, tx, a, now)
		})
		return err
	})
	return result, err
}

func parseBooking(body []byte, d draft) (booking.Change, error) {
	var c booking.Change
	fields, err := decodeObject(body, &c, "expectedVersion", "status")
	if err != nil {
		return c, err
	}
	if !exactFields(fields, "expectedVersion", "status", "confirmedSeats") &&
		!(exactFields(fields, "expectedVersion", "status", "confirmedSeats", "acceptBelowMinimum") && present(fields["acceptBelowMinimum"])) {
		return c, invalidField("confirmedSeats", "Укажи число мест или null для брони команды")
	}
	switch {
	case c.Version < 1 || c.Version > maxExactInteger:
		return c, invalidField("expectedVersion", "Укажи версию игры")
	case d.Version != c.Version:
		return c, ErrVersion
	case c.Status != "REQUESTED" && c.Status != "CONFIRMED" && c.Status != "DECLINED":
		return c, invalidField("status", "Выбери состояние брони")
	case c.Seats != nil && (c.Status != "CONFIRMED" || *c.Seats < 1 || *c.Seats > math.MaxInt32):
		return c, invalidField("confirmedSeats", "Число мест можно указать только при подтверждении брони")
	case c.Seats != nil && *c.Seats < d.MinToBook && !c.AcceptBelowMinimum:
		return c, invalidField("acceptBelowMinimum", "Подтверди меньший состав или измени минимум")
	}
	return c, nil
}

func (s Service) ListTasks(ctx context.Context, teamID string, caller identity.Actor) ([]booking.Task, error) {
	var tasks []booking.Task
	err := s.withActor(ctx, teamID, caller, teams.Participate, gameTx{snapshot: true}, func(tx pgx.Tx, a actor) error {
		if err := catalog.RefreshReviews(ctx, tx, &a.teamID, "", s.Access.Now()); err != nil {
			return err
		}
		var err error
		tasks, err = booking.List(ctx, tx, a.bookingActor())
		return err
	})
	return tasks, err
}

func (s Service) ResolveTask(ctx context.Context, teamID, id string, caller identity.Actor, cmd Command) (booking.Task, error) {
	if !validID(id) {
		return booking.Task{}, teams.ErrNotFound
	}
	var result booking.Task
	// Follow the booking writer's lock order. A conflict or migration that
	// commits while this command waits must invalidate the access check.
	err := s.withActor(ctx, teamID, caller, teams.Participate, gameTx{taskID: id}, func(tx pgx.Tx, a actor) error {
		task, err := booking.Lock(ctx, tx, a.bookingActor(), id)
		if err != nil {
			return err
		}
		if err := caller.RequireActive(ctx, tx, s.Access.Now); err != nil {
			return err
		}
		result, err = runCommand(ctx, tx, a, "resolveTask", cmd, func(body []byte) (booking.Task, error) {
			var r booking.Resolution
			fields, err := decodeObject(body, &r, "expectedVersion", "decision")
			if err != nil || !exactFields(fields, "expectedVersion", "decision") || r.Version < 1 || r.Version > maxExactInteger {
				return booking.Task{}, invalidField("", "Проверь версию задачи и решение")
			}
			if r.Version != task.Version {
				return booking.Task{}, ErrVersion
			}
			resolved, err := booking.Resolve(ctx, tx, a.bookingActor(), task, r)
			if errors.Is(err, booking.ErrDecision) {
				return booking.Task{}, invalidField("decision", "Выбери доступное решение или измени условия игры")
			}
			if err == nil && task.SourceChange != nil {
				err = s.resolveSource(ctx, tx, a, task, r.Decision)
			}
			return resolved, err
		})
		return err
	})
	return result, err
}
