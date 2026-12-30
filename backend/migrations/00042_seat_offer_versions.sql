-- +goose Up
-- The first invitation is also the Mini App's handle for the hold. Keep
-- it across reissues. seat_offer_id always identifies the current buttons.
ALTER TABLE registration ADD COLUMN original_offer_id uuid,
    ADD CONSTRAINT original_offer_held CHECK (original_offer_id IS NULL OR seat_offer_id IS NOT NULL);

-- Older jobs recorded the recipient at bind time only. Preserve that
-- evidence, including the actual chat of an unconfirmed attempt.
UPDATE delivery_job j SET payload=j.payload || jsonb_build_object('chatId',
    coalesce((SELECT a.chat_id FROM delivery_attempt a WHERE a.job_id=j.id AND a.attempt=j.attempts),t.chat_id))
    || CASE WHEN j.status IN ('PENDING','LEASED') AND NOT (j.payload ? 'memberId')
            THEN jsonb_build_object('memberId',m.member_id) ELSE '{}'::jsonb END
FROM registration r JOIN team t ON t.id=r.team_id
LEFT JOIN registration_responsible m ON m.registration_id=r.id
WHERE j.dedupe_key='seat-offer:'||r.seat_offer_id AND j.kind='SEAT_OFFER'
  AND j.team_id=r.team_id AND j.game_id=r.game_id;

-- Call under the game lock, in a fresh statement after changing the captain
-- or binding. Do not retry an uncertain send to the same address. A send in
-- flight retains its lease and can finish only its own version.
-- +goose StatementBegin
CREATE FUNCTION reconcile_seat_offers(target_team uuid, target_game uuid)
RETURNS void LANGUAGE sql AS $$
    WITH changed AS (
        SELECT r.id,r.seat_offer_id AS previous,j.id AS job,j.status,t.chat_id,m.member_id,
               j.payload->>'chatId'=t.chat_id::text AS same_chat,
               CASE WHEN j.id IS NULL THEN r.seat_offer_id ELSE gen_random_uuid() END AS token
        FROM registration r
        JOIN game g ON g.team_id=r.team_id AND g.id=r.game_id
        JOIN team t ON t.id=g.team_id
        LEFT JOIN registration_responsible m ON m.registration_id=r.id
        LEFT JOIN delivery_job j ON j.team_id=r.team_id AND j.game_id=r.game_id
            AND j.kind='SEAT_OFFER' AND j.dedupe_key='seat-offer:'||r.seat_offer_id
        WHERE r.team_id=target_team AND r.game_id=target_game AND r.seat_offer_id IS NOT NULL
          AND t.status='ACTIVE' AND g.status='PUBLISHED' AND g.roster_frozen_at IS NULL
          AND g.archived_at IS NULL AND g.starts_at>clock_timestamp()
          AND (j.id IS NULL OR ((j.payload ? 'memberId' OR (j.status='SUPERSEDED' AND j.last_error IS NULL))
                               AND j.payload->>'memberId' IS DISTINCT FROM m.member_id::text)
               OR j.payload->>'chatId' IS DISTINCT FROM t.chat_id::text)
    ), reissued AS (
        UPDATE registration r SET original_offer_id=coalesce(r.original_offer_id,r.seat_offer_id),
            seat_offer_id=c.token
        FROM changed c WHERE r.id=c.id AND c.job IS NOT NULL
    ), retired AS (
        UPDATE delivery_job j SET status='SUPERSEDED',lease_until=NULL,updated_at=clock_timestamp()
        FROM changed c WHERE j.id=c.job AND j.status IN ('PENDING','LEASED')
    ), closed AS (
        INSERT INTO delivery_job(team_id,game_id,kind,dedupe_key,payload)
        SELECT target_team,target_game,'CLOSE_SEAT_OFFER','close-seat-offer:'||previous,
               jsonb_build_object('registrationId',id,'offerId',previous)
        FROM changed WHERE same_chat AND status IN ('SENDING','SENT')
        ON CONFLICT (dedupe_key) DO NOTHING
    )
    INSERT INTO delivery_job(team_id,game_id,kind,dedupe_key,payload)
    SELECT target_team,target_game,'SEAT_OFFER','seat-offer:'||token,
           jsonb_build_object('registrationId',id,'offerId',token,'memberId',member_id,'chatId',chat_id)
    FROM changed WHERE member_id IS NOT NULL;
$$;
-- +goose StatementEnd

-- Recover holds already stranded by an earlier transfer or migration.
SELECT reconcile_seat_offers(locked.team_id,locked.id) FROM (
    SELECT g.team_id,g.id FROM game g
    WHERE g.status='PUBLISHED' AND g.roster_frozen_at IS NULL AND g.starts_at>clock_timestamp()
      AND EXISTS (SELECT FROM registration r WHERE r.game_id=g.id AND r.seat_offer_id IS NOT NULL)
    ORDER BY g.id FOR UPDATE
) locked;

-- +goose Down
DROP FUNCTION reconcile_seat_offers(uuid,uuid);
ALTER TABLE registration DROP COLUMN original_offer_id;
