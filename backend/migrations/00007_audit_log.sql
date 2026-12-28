-- +goose Up
CREATE TABLE audit_log (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    team_id uuid NOT NULL REFERENCES team(id),
    actor_id uuid NOT NULL REFERENCES app_user(id),
    action text NOT NULL CHECK (action <> ''),
    entity_type text NOT NULL CHECK (entity_type <> ''),
    entity_id uuid NOT NULL,
    -- Only explicitly selected changes, never a request or a whole row.
    changes jsonb NOT NULL CHECK (jsonb_typeof(changes) = 'object'),
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX audit_log_team_entity_idx
    ON audit_log (team_id, entity_type, entity_id, created_at);

-- +goose Down
DROP TABLE audit_log;
