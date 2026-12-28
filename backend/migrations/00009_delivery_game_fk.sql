-- +goose Up
-- Existing installations may have delivery history from before game existed.
-- Preserve those rows while enforcing the relationship for new jobs.
ALTER TABLE delivery_job ADD CONSTRAINT delivery_job_team_game_fk
    FOREIGN KEY (team_id, game_id) REFERENCES game(team_id, id) NOT VALID;

-- +goose StatementBegin
DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM delivery_job d
        WHERE d.game_id IS NOT NULL AND NOT EXISTS (
            SELECT 1 FROM game g WHERE g.team_id = d.team_id AND g.id = d.game_id
        )
    ) THEN
        ALTER TABLE delivery_job VALIDATE CONSTRAINT delivery_job_team_game_fk;
    END IF;
END $$;
-- +goose StatementEnd

-- +goose Down
ALTER TABLE delivery_job DROP CONSTRAINT delivery_job_team_game_fk;
