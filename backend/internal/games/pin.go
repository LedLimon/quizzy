package games

import (
	"cmp"
	"context"
	"errors"
	"math"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/LedLimon/quizzy/backend/internal/delivery"
	"github.com/LedLimon/quizzy/backend/internal/identity"
	"github.com/LedLimon/quizzy/backend/internal/telegram"
)

type Pin = delivery.Pin

var ErrPinUnknown = errors.New("check the previous Telegram message before retrying")

// RenderPin reads the published games and both lists from one snapshot.
// As in preview, the period follows the team but a game's time zone and
// display options are those saved at publication.
func (s Service) RenderPin(ctx context.Context, teamID string, publicationID *string) (telegram.PinPayload, error) {
	var payload telegram.PinPayload
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead}, func(tx pgx.Tx) error {
		var err error
		payload, err = s.renderPublication(ctx, tx, teamID, publicationID)
		return err
	})
	return payload, err
}

// Edits must validate the exact same post in their own uncommitted transaction.
func (s Service) renderPublication(ctx context.Context, tx pgx.Tx, teamID string, publicationID *string) (telegram.PinPayload, error) {
	a := actor{teamID: teamID}
	format := cmp.Or(s.PinFormat, telegram.PinRich)
	if err := tx.QueryRow(ctx, `SELECT t.time_zone, t.public_key, coalesce(p.format,$3)
		FROM team t LEFT JOIN publication p ON p.team_id=t.id AND p.id=$2
		WHERE t.id=$1 AND ($2::uuid IS NULL OR p.id IS NOT NULL)`, teamID, publicationID, format).
		Scan(&a.timeZone, &a.publicKey, &format); err != nil {
		return telegram.PinPayload{}, err
	}
	zone, err := time.LoadLocation(a.timeZone)
	if err != nil || a.timeZone == "" || a.timeZone == "Local" {
		return telegram.PinPayload{}, invalidField("timeZone", "Проверь часовой пояс команды")
	}
	now := s.Access.Now().In(zone)
	start := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, zone)
	games, err := readSchedule(ctx, tx, teamID, nil, publicationID, now, start.AddDate(0, 0, 14))
	if err != nil {
		return telegram.PinPayload{}, err
	}
	lineups, err := scheduleLineups(ctx, tx, teamID, games)
	if err != nil {
		return telegram.PinPayload{}, err
	}
	schedule := s.newSchedule(a, start)
	for _, g := range games {
		_, pin := g.scheduleEntry(a, lineups[g.ID], now)
		schedule.Games = append(schedule.Games, pin)
	}
	return telegram.Render(schedule, format)
}

func (s Service) newSchedule(a actor, start time.Time) telegram.PinSchedule {
	// Local validation also runs with Telegram disabled.
	link := cmp.Or(s.MiniAppURL, "https://t.me/quizzy_bot/quiz") + "?startapp=" + a.publicKey
	return telegram.PinSchedule{PeriodStart: start, MyGamesURL: link}
}

type pinDecision struct {
	delivery.PinAttempt
	Decision  string `json:"decision"`
	MessageID int64  `json:"messageId"`
}

func parsePinDecision(body []byte) (pinDecision, error) {
	var d pinDecision
	fields, err := decodeObject(body, &d)
	if err != nil {
		return d, err
	}
	if !validID(d.JobID) || !present(fields["attempt"]) || d.Attempt < 0 || d.Attempt > math.MaxInt32 {
		return d, invalidField("", "Проверь данные попытки доставки")
	}
	d.JobID = strings.ToLower(d.JobID)
	switch d.Decision {
	case "ABSENT":
		if exactFields(fields, "jobId", "attempt", "decision") {
			return d, nil
		}
	case "FOUND":
		if exactFields(fields, "jobId", "attempt", "decision", "messageId") && d.MessageID > 0 && d.MessageID <= maxExactInteger {
			return d, nil
		}
		return d, invalidField("messageId", "Укажи номер найденного сообщения")
	}
	return d, invalidField("decision", "Проверь результат поиска сообщения")
}

func repairDecision(cmd *Command) (pinDecision, error) {
	if len(cmd.Body) == 0 {
		cmd.Body = []byte("{}")
		return pinDecision{}, nil
	}
	return parsePinDecision(cmd.Body)
}

func (d pinDecision) apply(ctx context.Context, tx pgx.Tx, teamID string, publicationID *string, attempt *delivery.PinAttempt) error {
	if attempt == nil || *attempt != d.PinAttempt {
		return ErrPinUnknown
	}
	review := delivery.Review{TeamID: teamID, PublicationID: publicationID, JobID: d.JobID, Attempt: d.Attempt}
	var err error
	if d.Decision == "FOUND" {
		err = review.Confirm(ctx, tx, d.MessageID)
	} else {
		err = review.Retry(ctx, tx)
	}
	if errors.Is(err, delivery.ErrStaleReview) {
		return ErrPinUnknown
	}
	return err
}

// RepairPin supports clients predating publication IDs.
func (s Service) RepairPin(ctx context.Context, teamID string, caller identity.Actor, cmd Command) (Pin, error) {
	d, err := repairDecision(&cmd)
	if err != nil {
		return Pin{}, err
	}
	return scheduleCommand(ctx, s, teamID, caller, "repairPin", cmd, func(tx pgx.Tx, a actor, _ []byte) (Pin, error) {
		// Old clients cannot identify a post. Never guess when the team has several.
		var count int
		var id string
		if err := tx.QueryRow(ctx, "SELECT count(*), coalesce(min(id::text),'') FROM publication WHERE team_id=$1",
			a.teamID).Scan(&count, &id); err != nil {
			return Pin{}, err
		}
		if count > 1 {
			return Pin{}, ErrPinUnknown
		}
		if count == 1 {
			pub, err := repairPublication(ctx, tx, a, id, d, cmd.Key)
			return pub.Pin, err
		}
		if d.Decision != "" {
			pin, _, err := delivery.ReadPin(ctx, tx, a.teamID)
			if err != nil {
				return Pin{}, err
			}
			if err := d.apply(ctx, tx, a.teamID, nil, pin.Review); err != nil {
				return Pin{}, err
			}
			pin, active, err := delivery.ReadPin(ctx, tx, a.teamID)
			// A historical success cannot confirm the newly checked post.
			if err != nil || active || pin.Review != nil {
				return pin, err
			}
		}
		return repairLegacyPin(ctx, tx, a, cmd.Key)
	})
}

func repairLegacyPin(ctx context.Context, tx pgx.Tx, a actor, key string) (Pin, error) {
	pin, active, err := delivery.ReadPin(ctx, tx, a.teamID)
	if err != nil {
		return Pin{}, err
	}
	if pin.Review != nil {
		return Pin{}, ErrPinUnknown
	}
	// An edit already in flight may have skipped pinChatMessage. Only
	// coalesce with a job we can still lock before a worker claims it.
	if _, err := tx.Exec(ctx, "UPDATE team SET pin_repair_id=gen_random_uuid() WHERE id=$1", a.teamID); err != nil {
		return Pin{}, err
	}
	if active {
		pending, err := tx.Exec(ctx, `SELECT id FROM delivery_job WHERE team_id=$1 AND kind='REFRESH_PIN'
				AND status='PENDING' AND payload->>'revision'=$2::bigint::text FOR UPDATE`, a.teamID, pin.ScheduleRevision)
		if err != nil || pending.RowsAffected() > 0 {
			return pin, err
		}
	}
	pin.Status = "PENDING"
	return pin, queueMessage(ctx, tx, a, nil, pin.ScheduleRevision, "repair", key)
}

func queueGameUpdate(ctx context.Context, tx pgx.Tx, a actor, gameID, reason, key string) error {
	var publicationID *string
	var revision int64
	err := tx.QueryRow(ctx, `
		UPDATE team t SET schedule_revision=t.schedule_revision+1, updated_at=now()
		FROM game g WHERE t.id=$1 AND g.team_id=t.id AND g.id=$2
		RETURNING g.publication_id, t.schedule_revision`, a.teamID, gameID).Scan(&publicationID, &revision)
	if err != nil {
		return err
	}
	return queueMessage(ctx, tx, a, publicationID, revision, reason, key)
}
