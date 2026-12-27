-- +goose Up
CREATE TABLE app_session (
    token_hash bytea PRIMARY KEY,
    user_id uuid NOT NULL REFERENCES app_user(id),
    suggested_team_id uuid REFERENCES team(id) ON DELETE SET NULL,
    login_key uuid NOT NULL,
    logout_key uuid,
    logout_hash bytea,
    expires_at timestamptz NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (user_id, login_key),
    UNIQUE (user_id, logout_key),
    CHECK ((logout_key IS NULL) = (logout_hash IS NULL))
);

CREATE INDEX app_session_expiry_idx ON app_session (expires_at);

-- +goose Down
DROP TABLE app_session;
