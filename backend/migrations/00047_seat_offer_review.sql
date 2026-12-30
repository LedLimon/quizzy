-- +goose Up
-- Older manual checks only recorded an operator-supplied number. They
-- never prove ownership, even if both copies of the address match.
ALTER TABLE delivery_attempt ADD COLUMN offer_review text
    CHECK (offer_review IS NULL OR (offer_review IN ('FOUND','ABSENT','REISSUE') AND checked_at IS NOT NULL
           AND checked_chat_id IS NOT DISTINCT FROM chat_id
           AND (offer_review <> 'FOUND' OR checked_message_id IS NOT NULL)));

CREATE OR REPLACE VIEW seat_offer_message AS
    SELECT j.team_id, j.game_id, a.chat_id, j.message_id,
           j.dedupe_key, j.payload->>'registrationId' AS registration_id,
           j.payload->>'memberId' AS member_id
    FROM delivery_job j JOIN delivery_attempt a ON a.job_id=j.id AND a.attempt=j.attempts
    WHERE j.kind='SEAT_OFFER' AND j.status='SENT' AND j.message_id>0
      AND j.dedupe_key='seat-offer:'||(j.payload->>'offerId')
      AND a.chat_id<0 AND (a.checked_at IS NULL OR (
          a.offer_review='FOUND' AND a.checked_chat_id=a.chat_id
          AND a.checked_message_id=j.message_id AND j.payload->>'chatId'=a.chat_id::text
      ));

-- +goose Down
CREATE OR REPLACE VIEW seat_offer_message AS
    SELECT j.team_id, j.game_id, a.chat_id, j.message_id,
           j.dedupe_key, j.payload->>'registrationId' AS registration_id,
           j.payload->>'memberId' AS member_id
    FROM delivery_job j JOIN delivery_attempt a ON a.job_id=j.id AND a.attempt=j.attempts
    WHERE j.kind='SEAT_OFFER' AND j.status='SENT' AND j.message_id>0
      AND j.dedupe_key='seat-offer:'||(j.payload->>'offerId')
      AND a.chat_id<0 AND a.checked_at IS NULL;

ALTER TABLE delivery_attempt DROP COLUMN offer_review;
