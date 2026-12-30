package telegram

import (
	"context"
	"errors"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/LedLimon/quizzy/backend/internal/roster/queue"
	"github.com/LedLimon/quizzy/backend/internal/teams"
)

// Only classify authenticated group updates. A FOUND address and both
// button targets come from Telegram's original message, never command text.
type offerReview struct {
	JobID    string
	Attempt  int
	Decision string
	OfferID  string `json:",omitempty"`
}

func (c Client) reviewOfferCommand(m *message) (string, event) {
	fields := strings.Fields(m.Text)
	if len(fields) != 4 || m.ForwardOrigin != nil ||
		(fields[0] != "/review_offer" && (c.Username == "" || !strings.EqualFold(fields[0], "/review_offer@"+c.Username))) {
		return "", event{}
	}
	job, err := uuid.Parse(fields[2])
	if err != nil || job.String() != fields[2] {
		return "", event{}
	}
	attempt, err := strconv.ParseInt(fields[3], 10, 32)
	if err != nil || attempt <= 0 {
		return "", event{}
	}
	r := &offerReview{JobID: job.String(), Attempt: int(attempt), Decision: fields[1]}
	e := event{ChatID: m.Chat.ID, UserID: m.From.ID, OfferReview: r}
	switch r.Decision {
	case "FOUND":
		p := m.ReplyTo
		if p == nil || p.ID <= 0 || p.Date <= 0 || !p.Chat.group() || p.Chat.ID != m.Chat.ID ||
			c.BotID <= 0 || !p.From.IsBot || p.From.ID != c.BotID || p.SenderChat != nil || p.ForwardOrigin != nil {
			return "", event{}
		}
		rows := p.Markup.Rows
		if len(rows) != 1 || len(rows[0]) != 2 {
			return "", event{}
		}
		token, ok := strings.CutPrefix(rows[0][0].CallbackData, "a:")
		offer, err := uuid.Parse(token)
		if !ok || err != nil || len(token) != 32 || rows[0][1].CallbackData != "d:"+token {
			return "", event{}
		}
		r.OfferID, e.MessageID = offer.String(), p.ID
	case "ABSENT", "REISSUE":
		if m.ReplyTo != nil {
			return "", event{}
		}
	default:
		return "", event{}
	}
	return "offer_review", e
}

// Snapshot the manager before getChatMember. Don't let a delayed response
// cross a membership change, migration or a decision on the hold.
func (s Updates) prepareOfferReview(ctx context.Context, e event) (operation, error) {
	r := e.OfferReview
	var team, game, actor string
	var version int64
	err := s.Pool.QueryRow(ctx, `
		SELECT g.team_id,g.id,m.user_id,m.version
		FROM team t JOIN game g ON g.team_id=t.id
		JOIN delivery_job j ON j.team_id=t.id AND j.game_id=g.id
		JOIN team_member m ON m.team_id=t.id JOIN app_user u ON u.id=m.user_id
		WHERE t.chat_id=$1 AND t.status='ACTIVE' AND j.id=$2 AND j.kind='SEAT_OFFER'
			AND j.attempts=$3 AND j.status IN ('UNKNOWN','SENT')
			AND u.telegram_user_id=$4 AND m.active AND (m.role IN ('CAPTAIN','ADMIN') OR current_captain(g,m))`,
		e.ChatID, r.JobID, r.Attempt, e.UserID).Scan(&team, &game, &actor, &version)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	present, err := s.Client.IsMember(ctx, e.ChatID, e.UserID)
	if err != nil || !present {
		return nil, err
	}
	return func(ctx context.Context, tx pgx.Tx) error {
		if err := teams.LockChat(ctx, tx, e.ChatID); err != nil {
			if errors.Is(err, teams.ErrChatConflict) || errors.Is(err, teams.ErrNotFound) || errors.Is(err, teams.ErrUnavailable) {
				return nil
			}
			return err
		}
		g, err := queue.Lock(ctx, tx, team, game)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		return r.apply(ctx, tx, e, g, actor, version)
	}, nil
}

// The game lock orders the review with PASS, callback answers and changes
// of captain. Lock the memberships and the exact attempt before checking
// kickoff. No queued Telegram operation is itself proof of a current hold.
func (r offerReview) apply(ctx context.Context, tx pgx.Tx, e event, g queue.Game, actor string, version int64) error {
	var registration, offer string
	err := tx.QueryRow(ctx, `
		SELECT h.id,h.seat_offer_id
		FROM team t JOIN game g ON g.team_id=t.id
		JOIN team_member op ON op.team_id=t.id
		JOIN registration h ON h.team_id=t.id AND h.game_id=g.id
		JOIN registration_responsible m ON m.registration_id=h.id
		JOIN delivery_job j ON j.team_id=t.id AND j.game_id=g.id AND j.kind='SEAT_OFFER'
			AND j.dedupe_key='seat-offer:'||h.seat_offer_id
		JOIN delivery_attempt a ON a.job_id=j.id AND a.attempt=j.attempts
		WHERE t.id=$1 AND g.id=$2 AND t.chat_id=$3 AND t.status='ACTIVE' AND t.bot_can_send
			AND op.user_id=$4 AND op.active AND op.version=$5
			AND (op.role IN ('CAPTAIN','ADMIN') OR current_captain(g,op))
			AND j.id=$6 AND a.attempt=$7 AND a.chat_id=t.chat_id AND a.offer_review IS NULL
			AND h.status='WAITLIST' AND g.archived_at IS NULL
			AND j.payload->>'chatId'=a.chat_id::text AND j.payload->>'registrationId'=h.id::text
			AND j.payload->>'memberId'=m.member_id::text AND j.payload->>'offerId'=h.seat_offer_id::text
			AND ((j.status='UNKNOWN' AND a.checked_at IS NULL)
				OR ($8='REISSUE' AND j.status='SENT' AND a.checked_at IS NOT NULL AND a.checked_chat_id=a.chat_id))
			AND ($8<>'FOUND' OR (h.seat_offer_id::text=$9 AND NOT EXISTS (
				SELECT FROM delivery_attempt prev WHERE prev.job_id=j.id AND prev.checked_at IS NOT NULL
			)))
		FOR UPDATE OF j,a FOR SHARE OF op,m FOR SHARE OF t NOWAIT`,
		g.TeamID, g.GameID, e.ChatID, actor, version, r.JobID, r.Attempt, r.Decision, r.OfferID).Scan(&registration, &offer)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if open, err := g.Open(ctx, tx); err != nil || !open {
		return err
	}

	if r.Decision == "FOUND" {
		// Even a matching keyboard must not redirect an edit to a known
		// publication or to another delivery in the same chat.
		var taken bool
		err = tx.QueryRow(ctx, `
			SELECT EXISTS (SELECT FROM publication WHERE chat_id=$1 AND message_id=$2)
				OR EXISTS (SELECT FROM delivery_job j JOIN delivery_attempt a ON a.job_id=j.id AND a.attempt=j.attempts
					WHERE a.chat_id=$1 AND j.message_id=$2 AND j.status='SENT')`, e.ChatID, e.MessageID).Scan(&taken)
		if err != nil || taken {
			return err
		}
	}

	// Keep any pre-upgrade manual evidence intact. The audit entry records
	// the decision and its time even when retiring a legacy checked address.
	_, err = tx.Exec(ctx, `
		UPDATE delivery_attempt SET offer_review=$3,checked_at=coalesce(checked_at,clock_timestamp()),
			checked_chat_id=chat_id,checked_message_id=coalesce(checked_message_id,nullif($4::bigint,0))
		WHERE job_id=$1 AND attempt=$2`, r.JobID, r.Attempt, r.Decision, e.MessageID)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
		UPDATE delivery_job SET status=CASE WHEN $2='FOUND' THEN 'SENT' ELSE 'SUPERSEDED' END,
			message_id=coalesce(nullif($3::bigint,0),message_id),last_error=NULL,updated_at=clock_timestamp()
		WHERE id=$1`, r.JobID, r.Decision, e.MessageID)
	if err != nil {
		return err
	}
	if r.Decision != "FOUND" {
		// Rotate even on ABSENT: a late original must never identify the
		// next attempt. The Mini App's handle and FIFO position survive.
		_, err = tx.Exec(ctx, `
			WITH renewed AS (
				UPDATE registration SET original_offer_id=coalesce(original_offer_id,seat_offer_id),
					seat_offer_id=gen_random_uuid()
				WHERE id=$1 RETURNING seat_offer_id
			)
			INSERT INTO delivery_job(team_id,game_id,kind,dedupe_key,payload)
			SELECT j.team_id,j.game_id,j.kind,'seat-offer:'||n.seat_offer_id,
				j.payload||jsonb_build_object('offerId',n.seat_offer_id)
			FROM delivery_job j CROSS JOIN renewed n WHERE j.id=$2`, registration, r.JobID)
		if err != nil {
			return err
		}
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO audit_log(team_id,actor_id,action,entity_type,entity_id,changes)
		VALUES ($1,$2,'SEAT_OFFER_REVIEWED','DELIVERY_JOB',$3,
			jsonb_build_object('attempt',$4::integer,'decision',$5::text,'offerId',$6::text))`,
		g.TeamID, actor, r.JobID, r.Attempt, r.Decision, offer)
	return err
}
