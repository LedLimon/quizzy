package games

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/LedLimon/quizzy/backend/internal/delivery"
	"github.com/LedLimon/quizzy/backend/internal/identity"
	"github.com/LedLimon/quizzy/backend/internal/teams"
)

// PublicationDelivery describes one post, even when the team has several.
type PublicationDelivery struct {
	Status           string               `json:"status"`
	CanSend          bool                 `json:"canSend"`
	Format           *string              `json:"format"`
	MessageID        *int64               `json:"messageId"`
	Revision         int64                `json:"revision"`
	RenderedRevision *int64               `json:"renderedRevision"`
	LastSuccessAt    *time.Time           `json:"lastSuccessAt"`
	Review           *delivery.PinAttempt `json:"review,omitempty"`
}

func publications(ctx context.Context, tx pgx.Tx, a actor, id string) ([]Publication, error) {
	rows, err := tx.Query(ctx, `
		SELECT p.id, p.format, p.status, p.can_send AND t.bot_can_deliver, t.bot_can_deliver,
			CASE WHEN p.chat_id=t.chat_id THEN p.message_id END,
			p.revision, p.rendered_revision, p.last_success_at,
			coalesce(p.review_job_id::text,''), coalesce(p.review_attempt,0), p.attempted_chat_id,
			ARRAY(SELECT g.id FROM game g WHERE g.team_id=p.team_id AND g.publication_id=p.id
				ORDER BY g.starts_at, g.id)
		FROM publication_delivery p JOIN team t ON t.id=p.team_id
		WHERE p.team_id=$1 AND ($2='' OR p.id=nullif($2,'')::uuid)
		ORDER BY p.created_at DESC, p.id`, a.teamID, id)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Publication, error) {
		d := &PublicationDelivery{}
		p := Publication{TeamID: a.teamID, Delivery: d}
		var review delivery.PinAttempt
		var attempted *int64
		if err := row.Scan(&p.ID, &d.Format, &d.Status, &d.CanSend, &p.Pin.CanPin, &d.MessageID,
			&d.Revision, &d.RenderedRevision, &d.LastSuccessAt, &review.JobID, &review.Attempt,
			&attempted, &p.GameIDs); err != nil {
			return Publication{}, err
		}
		if review.JobID != "" {
			review.JobID = delivery.ReviewID(review.JobID, attempted, a.chatID)
			d.Review = &review
		}
		d.LastSuccessAt = utc(d.LastSuccessAt)
		p.Pin.Status, p.Pin.Review = d.Status, d.Review
		p.Pin.LastSuccessAt, p.Pin.ScheduleRevision, p.Pin.RenderedRevision = d.LastSuccessAt, d.Revision, d.RenderedRevision
		return p, nil
	})
}

func (s Service) ListPublications(ctx context.Context, teamID string, caller identity.Actor) ([]Publication, error) {
	var result []Publication
	err := s.withActor(ctx, teamID, caller, teams.ManageTeam, gameTx{snapshot: true}, func(tx pgx.Tx, a actor) error {
		var err error
		result, err = publications(ctx, tx, a, "")
		return err
	})
	return result, err
}

func readPublication(ctx context.Context, tx pgx.Tx, a actor, id string) (Publication, error) {
	items, err := publications(ctx, tx, a, id)
	if err != nil {
		return Publication{}, err
	}
	if len(items) != 1 {
		return Publication{}, teams.ErrNotFound
	}
	return items[0], nil
}

func queueMessage(ctx context.Context, tx pgx.Tx, a actor, id *string, revision int64, reason, key string) error {
	payload, err := json.Marshal(map[string]any{"revision": revision, "reason": reason})
	if err != nil {
		return err
	}
	return (delivery.Queue{}).Enqueue(ctx, tx, delivery.Job{
		TeamID: a.teamID, PublicationID: id, Kind: "REFRESH_PIN",
		DedupeKey: reason + ":" + a.teamID + ":" + a.userID + ":" + key, Payload: payload,
	})
}

func queuePublication(ctx context.Context, tx pgx.Tx, a actor, id string, revision int64, reason, key string) (Publication, error) {
	if err := queueMessage(ctx, tx, a, &id, revision, reason, id+":"+key); err != nil {
		return Publication{}, err
	}
	return readPublication(ctx, tx, a, id)
}

func (s Service) RepairPublication(ctx context.Context, teamID, id string, caller identity.Actor, cmd Command) (Publication, error) {
	if !validID(id) {
		return Publication{}, teams.ErrNotFound
	}
	id = strings.ToLower(id)
	cmd.Target = id + "\x00" + cmd.Target
	decision, err := repairDecision(&cmd)
	if err != nil {
		return Publication{}, err
	}
	return scheduleCommand(ctx, s, teamID, caller, "repairPublication", cmd, func(tx pgx.Tx, a actor, _ []byte) (Publication, error) {
		return repairPublication(ctx, tx, a, id, decision, cmd.Key)
	})
}

func repairPublication(ctx context.Context, tx pgx.Tx, a actor, id string, d pinDecision, key string) (Publication, error) {
	p, err := readPublication(ctx, tx, a, id)
	if err != nil {
		return Publication{}, err
	}
	if d.Decision != "" {
		if err := d.apply(ctx, tx, a.teamID, &id, p.Delivery.Review); err != nil {
			return Publication{}, err
		}
		p, err = readPublication(ctx, tx, a, id)
		if err != nil || p.Delivery.Review != nil {
			return p, err
		}
	} else if p.Delivery.Review != nil {
		return Publication{}, ErrPinUnknown
	}
	// Invalidate only this post's cached render. Even if a newer roster
	// change supersedes the repair job, it must still probe the known ID.
	if p.Delivery.MessageID != nil {
		if _, err := tx.Exec(ctx, "UPDATE publication SET content_hash=NULL WHERE team_id=$1 AND id=$2", a.teamID, id); err != nil {
			return Publication{}, err
		}
	}
	if p.Delivery.Status == "PENDING" {
		if p.Delivery.MessageID == nil {
			return p, nil // never race a creation
		}
		// Only a job still waiting for its lease is guaranteed to see
		// the invalidation. An in-flight render may already be a no-op.
		waiting, err := tx.Exec(ctx, `SELECT id FROM delivery_job WHERE team_id=$1 AND publication_id=$2
			AND kind='REFRESH_PIN' AND status='PENDING' AND payload->>'revision'=$3::bigint::text FOR UPDATE`,
			a.teamID, id, p.Delivery.Revision)
		if err != nil || waiting.RowsAffected() > 0 {
			return p, err
		}
	}
	return queuePublication(ctx, tx, a, id, p.Delivery.Revision, "repair", key)
}
