-- +goose Up
CREATE TABLE game_source_snapshot (
    game_id uuid PRIMARY KEY REFERENCES game(id),
    original_version bigint NOT NULL CHECK (original_version > 0),
    accepted_version bigint NOT NULL CHECK (accepted_version >= original_version),
    accepted_data jsonb NOT NULL CHECK (jsonb_typeof(accepted_data) = 'object'),
    overrides jsonb NOT NULL CHECK (jsonb_typeof(overrides) = 'object'),
    rejected_version bigint
);

-- +goose Down
DROP TABLE game_source_snapshot;
