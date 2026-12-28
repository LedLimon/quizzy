-- +goose Up
-- Between sending a message and pinning it the message already exists.
-- Keep this evidence across retries and supersession, independently of
-- operator reviews. An observation without an ID means confirmed deletion.
ALTER TABLE delivery_attempt
    ADD COLUMN pin_observed_at timestamptz,
    ADD COLUMN pin_message_id bigint CHECK (pin_message_id > 0),
    ADD CHECK (pin_message_id IS NULL OR pin_observed_at IS NOT NULL);

ALTER TABLE delivery_job ADD COLUMN pin_hash bytea;

-- A repair belongs to the team, not to the render job that happened
-- to be pending. A late successful edit cannot clear a newer request.
ALTER TABLE team ADD COLUMN pin_repair_id uuid;

-- Both my_chat_member and a confirmed rejection of an outbound request
-- can disable delivery. Only the transition on an active team needs a task.
-- +goose StatementBegin
CREATE FUNCTION request_pin_repair() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    NEW.pin_repair_id := gen_random_uuid();
    INSERT INTO captain_task(team_id, kind, reason_key, data)
    SELECT NEW.id, 'PIN_REPAIR', 'pin-repair:' || NEW.pin_repair_id,
        jsonb_build_object('message', 'Верните боту права отправлять и закреплять сообщения, затем восстановите закреп', 'urgent', true)
    WHERE NOT EXISTS (SELECT FROM captain_task
        WHERE team_id = NEW.id AND kind = 'PIN_REPAIR' AND status = 'OPEN');
    RETURN NEW;
END $$;
-- +goose StatementEnd

CREATE TRIGGER pin_access_lost BEFORE UPDATE OF bot_can_deliver ON team
    FOR EACH ROW WHEN (OLD.bot_can_deliver AND NOT NEW.bot_can_deliver AND NEW.status = 'ACTIVE')
    EXECUTE FUNCTION request_pin_repair();

-- +goose Down
DROP TRIGGER pin_access_lost ON team;
DROP FUNCTION request_pin_repair();
ALTER TABLE team DROP COLUMN pin_repair_id;
ALTER TABLE delivery_job DROP COLUMN pin_hash;
ALTER TABLE delivery_attempt DROP COLUMN pin_message_id, DROP COLUMN pin_observed_at;
