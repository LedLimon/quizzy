package delivery

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/LedLimon/quizzy/backend/internal/roster/availability"
)

// A zero MessageID creates an invitation. All other calls must only edit
// the original post, without buttons or another mention.
type OfferMessage struct {
	OfferID   string
	MessageID int64
	Text      string
}

// ReconcileSeatOffers queues the initial invitation or replaces only the
// versions whose address changed. The caller holds the game lock.
func ReconcileSeatOffers(ctx context.Context, tx pgx.Tx, team, game string) error {
	_, err := tx.Exec(ctx, "SELECT reconcile_seat_offers($1,$2)", team, game)
	return err
}

var errOfferPaused = errors.New("seat unavailable")

// ResumeSeatOffers runs under the game lock. Count all holds before
// filtering jobs, so an earlier delivered offer keeps its priority.
func ResumeSeatOffers(ctx context.Context, tx pgx.Tx, team, game string, slots int) error {
	_, err := tx.Exec(ctx, `
		UPDATE delivery_job SET run_at=now(), last_error=NULL, updated_at=now()
		WHERE team_id=$1 AND game_id=$2 AND kind='SEAT_OFFER' AND status='PENDING'
			AND last_error=$3 AND dedupe_key IN (
				SELECT 'seat-offer:'||seat_offer_id FROM registration
				WHERE team_id=$1 AND game_id=$2 AND seat_offer_id IS NOT NULL
				ORDER BY queue_seq LIMIT $4
			)`, team, game, errOfferPaused.Error(), slots)
	return err
}

// CloseSeatOffers runs under the game lock before clearing one hold on
// removal, or all holds at kickoff/cancellation. A send already in flight
// will release its team lease before this edit can read the message ID.
func CloseSeatOffers(ctx context.Context, tx pgx.Tx, team, game string, registration *string, reason string) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO delivery_job(team_id,game_id,kind,dedupe_key,payload)
		SELECT r.team_id,r.game_id,'CLOSE_SEAT_OFFER','close-seat-offer:'||r.seat_offer_id,
			jsonb_build_object('registrationId',r.id,'offerId',r.seat_offer_id,'declined',$4::boolean)
		FROM registration r JOIN delivery_job j ON j.dedupe_key='seat-offer:'||r.seat_offer_id
		WHERE r.team_id=$1 AND r.game_id=$2 AND r.seat_offer_id IS NOT NULL
			AND ($3::uuid IS NULL OR r.id=$3) AND j.status IN ('SENDING','SENT')
		ON CONFLICT (dedupe_key) DO NOTHING`, team, game, registration, reason == "OFFER_DECLINED")
	return err
}

func (n *notification) reserveRecipient(ctx context.Context, tx pgx.Tx, j Job) (int64, string, string, error) {
	var user int64
	var member, name, guest string
	err := tx.QueryRow(ctx, `
		SELECT m.telegram_user_id,m.member_id,m.display_name,coalesce(r.guest_name,''),
			CASE WHEN $5='' THEN 0 ELSE `+availability.EarlierHoldsSQL+` END
		FROM registration r JOIN registration_responsible m ON m.registration_id=r.id
		WHERE r.team_id=$1 AND r.game_id=$2 AND r.id=$3 AND (
			($5='' AND r.status='MAIN' AND r.promoted_at IS NOT NULL AND r.promotion_number=$4)
			OR (r.status='WAITLIST' AND r.seat_offer_id=nullif($5,'')::uuid))
		FOR SHARE OF m`, j.TeamID, j.GameID, n.eventID, n.number, n.offer.OfferID).
		Scan(&user, &member, &name, &guest, &n.earlier)
	if err != nil || j.Kind != "SEAT_OFFER" {
		return user, name, guest, err
	}
	// Complete a legacy binding, but never redirect a version that was
	// queued for a different member or chat.
	tag, err := tx.Exec(ctx, `UPDATE delivery_job SET payload=payload ||
			jsonb_build_object('memberId',$2::text,'chatId',$3::bigint)
		WHERE dedupe_key=$1 AND (NOT payload ? 'memberId' OR payload->>'memberId'=$2)
			AND (NOT payload ? 'chatId' OR payload->>'chatId'=$3::bigint::text)`, j.DedupeKey, member, j.ChatID)
	if err == nil && tag.RowsAffected() == 0 {
		return 0, "", "", pgx.ErrNoRows
	}
	return user, name, guest, err
}

func (n *notification) renderOfferDecision(ctx context.Context, tx pgx.Tx, j Job) error {
	var name, title, when, status string
	err := tx.QueryRow(ctx, `
		SELECT p.message_id,coalesce('Легионер «'||r.guest_name||'»',m.display_name),
			g.title,to_char(g.starts_at AT TIME ZONE g.time_zone,'DD.MM.YYYY HH24:MI'),g.status
		FROM seat_offer_message p JOIN game g ON g.team_id=p.team_id AND g.id=p.game_id
		JOIN registration r ON r.game_id=g.id AND r.team_id=g.team_id AND r.id=$3
		LEFT JOIN team_member m ON m.team_id=r.team_id AND m.id=r.member_id
		WHERE p.team_id=$1 AND p.game_id=$2 AND p.registration_id=r.id::text
			AND p.dedupe_key='seat-offer:'||$4 AND p.chat_id=$5 AND r.seat_offer_id::text IS DISTINCT FROM $4`,
		j.TeamID, j.GameID, n.eventID, n.offer.OfferID, j.ChatID).
		Scan(&n.offer.MessageID, &name, &title, &when, &status)
	if err != nil {
		return err
	}
	result := "Приглашение закрыто"
	switch {
	case status == "CANCELLED":
		result = "Игра отменена"
	case status == "FINISHED":
		result = "Игра завершена"
	case j.Kind == "PROMOTED":
		result = "Место подтверждено"
	case n.declined:
		result = "Приглашение отклонено"
	}
	n.chatID = j.ChatID
	n.text = fmt.Sprintf("%s · %s\n<b>%s</b> · %s", result, visible(name), visible(title), when)
	return nil
}
