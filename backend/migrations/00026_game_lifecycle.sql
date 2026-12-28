-- +goose Up
CREATE INDEX ix_game_lifecycle ON game (starts_at, id) WHERE status = 'PUBLISHED';
CREATE INDEX ix_game_notifications ON delivery_job (team_id, game_id)
    WHERE game_id IS NOT NULL AND status IN ('PENDING','LEASED');

-- Once frozen, only the one transition from playing to archived can
-- update this row. Results and attendance belong in separate tables.
-- +goose StatementBegin
CREATE FUNCTION protect_frozen_game() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    archive_fields text[] := ARRAY['status','archived_at','cancellation_reason','version','updated_at'];
BEGIN
    IF TG_OP = 'UPDATE' AND OLD.status = 'PUBLISHED'
       AND NEW.status IN ('FINISHED','CANCELLED')
       AND to_jsonb(NEW) - archive_fields = to_jsonb(OLD) - archive_fields THEN
        RETURN NEW;
    END IF;
    RAISE EXCEPTION 'game history is immutable' USING ERRCODE = '23514';
END $$;
-- +goose StatementEnd

CREATE TRIGGER protect_frozen_game BEFORE UPDATE OR DELETE ON game
    FOR EACH ROW WHEN (OLD.roster_frozen_at IS NOT NULL)
    EXECUTE FUNCTION protect_frozen_game();

-- Also serialize writers outside the roster service (e.g. imports) with
-- the snapshot. Test the value returned *after* obtaining the game lock.
-- +goose StatementBegin
CREATE FUNCTION protect_frozen_registration() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    frozen_at timestamptz;
BEGIN
    FOR frozen_at IN SELECT roster_frozen_at FROM game
        WHERE id IN (OLD.game_id, NEW.game_id) ORDER BY id FOR UPDATE
    LOOP
        IF frozen_at IS NOT NULL THEN
            RAISE EXCEPTION 'registration history is immutable' USING ERRCODE = '23514';
        END IF;
    END LOOP;
    RETURN coalesce(NEW, OLD);
END $$;
-- +goose StatementEnd

-- Limit the guard to the actual history. Independent delivery metadata
-- (e.g. the out-of-order promotion_number backfill) can still be migrated.
CREATE TRIGGER protect_frozen_registration BEFORE INSERT OR DELETE OR UPDATE OF
    id, team_id, game_id, member_id, guest_name, invited_by, added_by, status,
    queue_seq, joined_at, promoted_at, left_at ON registration
    FOR EACH ROW EXECUTE FUNCTION protect_frozen_registration();

-- +goose Down
DROP TRIGGER protect_frozen_registration ON registration;
DROP FUNCTION protect_frozen_registration();
DROP TRIGGER protect_frozen_game ON game;
DROP FUNCTION protect_frozen_game();
DROP INDEX ix_game_notifications;
DROP INDEX ix_game_lifecycle;
