-- +goose Up
-- The Mini App and the chat must agree on who may answer. An inactive
-- inviter does not transfer their invitation to a different member.
CREATE VIEW registration_responsible AS
    SELECT r.team_id, r.game_id, r.id AS registration_id, m.id AS member_id,
           m.display_name, u.telegram_user_id
    FROM registration r
    JOIN game g ON g.team_id=r.team_id AND g.id=r.game_id
    JOIN team_member m ON m.team_id=r.team_id AND m.active
        AND m.id=coalesce(r.member_id,r.invited_by,g.captain_id)
        AND (r.member_id IS NOT NULL OR r.invited_by IS NOT NULL OR current_captain(g,m))
    JOIN app_user u ON u.id=m.user_id;

-- A button and a subsequent edit both need the original Telegram address.
-- Never inherit an address from the team's current chat after migration.
CREATE VIEW seat_offer_message AS
    SELECT j.team_id, j.game_id, a.chat_id, j.message_id,
           j.dedupe_key, j.payload->>'registrationId' AS registration_id,
           j.payload->>'memberId' AS member_id
    FROM delivery_job j JOIN delivery_attempt a ON a.job_id=j.id AND a.attempt=j.attempts
    WHERE j.kind='SEAT_OFFER' AND j.status='SENT' AND j.message_id>0
      AND j.dedupe_key='seat-offer:'||(j.payload->>'offerId')
      AND a.chat_id<0 AND a.checked_at IS NULL;

-- Offers already held when upgrading are still actionable, even after a
-- reschedule. Their original UUID remains the deduplication key.
INSERT INTO delivery_job(team_id,game_id,kind,dedupe_key,payload)
SELECT r.team_id,r.game_id,'SEAT_OFFER','seat-offer:'||r.seat_offer_id,
       jsonb_build_object('registrationId',r.id,'offerId',r.seat_offer_id)
FROM registration r JOIN game g ON g.team_id=r.team_id AND g.id=r.game_id
WHERE r.seat_offer_id IS NOT NULL AND g.status='PUBLISHED'
  AND g.roster_frozen_at IS NULL AND g.starts_at>now()
ON CONFLICT (dedupe_key) DO NOTHING;

-- +goose Down
DROP VIEW seat_offer_message;
DROP VIEW registration_responsible;
