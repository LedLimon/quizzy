-- +goose Up
-- One pending offer per waiting registration. Its identity belongs to this
-- offer, not to the member (who may leave and join the queue again).
ALTER TABLE registration
    ADD COLUMN seat_offer_id uuid,
    ADD COLUMN seat_offered_at timestamptz,
    ADD CONSTRAINT registration_seat_offer CHECK (
        (seat_offer_id IS NULL AND seat_offered_at IS NULL) OR
        (status = 'WAITLIST' AND seat_offer_id IS NOT NULL AND seat_offered_at IS NOT NULL)
    );

CREATE UNIQUE INDEX uq_seat_offer ON registration (seat_offer_id) WHERE seat_offer_id IS NOT NULL;

CREATE TRIGGER protect_frozen_offer BEFORE UPDATE OF seat_offer_id, seat_offered_at ON registration
    FOR EACH ROW WHEN (OLD.seat_offer_id IS DISTINCT FROM NEW.seat_offer_id
        OR OLD.seat_offered_at IS DISTINCT FROM NEW.seat_offered_at)
    EXECUTE FUNCTION protect_frozen_registration();

-- +goose Down
DROP TRIGGER protect_frozen_offer ON registration;
ALTER TABLE registration DROP COLUMN seat_offer_id, DROP COLUMN seat_offered_at;
