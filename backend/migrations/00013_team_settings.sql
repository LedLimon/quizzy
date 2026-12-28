-- +goose Up
ALTER TABLE team_settings
    ADD COLUMN providers text[] NOT NULL DEFAULT '{}',
    ADD COLUMN favorite_organizers text[] NOT NULL DEFAULT '{}',
    ADD COLUMN favorite_leagues text[] NOT NULL DEFAULT '{}';

-- Keep the live row and its composite key for existing draft readers.
-- Each replacement archives the exact previous values, including legacy
-- templates whose JSON only overrides some of the team defaults.
CREATE TABLE quiz_template_history (
    team_id uuid NOT NULL,
    key text NOT NULL,
    version bigint NOT NULL,
    snapshot jsonb NOT NULL CHECK (jsonb_typeof(snapshot) = 'object'),
    replaced_by uuid NOT NULL REFERENCES app_user(id),
    replaced_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (team_id, key, version),
    FOREIGN KEY (team_id, key) REFERENCES quiz_template(team_id, key)
);

-- +goose Down
DROP TABLE quiz_template_history;
ALTER TABLE team_settings
    DROP COLUMN favorite_leagues,
    DROP COLUMN favorite_organizers,
    DROP COLUMN providers;
