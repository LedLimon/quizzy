-- +goose Up
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION request_pin_repair() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    NEW.pin_repair_id := gen_random_uuid();
    INSERT INTO captain_task(team_id, kind, reason_key, data)
    SELECT NEW.id, 'PIN_REPAIR', 'pin-repair:' || NEW.pin_repair_id,
        jsonb_build_object('message', 'Верните боту права администратора и отправки сообщений. Проверьте доставку каждой публикации.', 'urgent', true)
    WHERE NOT EXISTS (SELECT FROM captain_task
        WHERE team_id = NEW.id AND kind = 'PIN_REPAIR' AND status = 'OPEN');
    RETURN NEW;
END $$;
-- +goose StatementEnd

UPDATE captain_task SET data=jsonb_set(data,'{message}',to_jsonb('Верните боту права администратора и отправки сообщений. Проверьте доставку каждой публикации.'::text)),
    version=version+1, updated_at=clock_timestamp()
WHERE kind='PIN_REPAIR' AND status='OPEN' AND data->>'message'='Верните боту права отправлять и закреплять сообщения, затем восстановите закреп';

-- +goose Down
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION request_pin_repair() RETURNS trigger LANGUAGE plpgsql AS $$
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
