-- +goose Up
CREATE TABLE delivery_job (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    team_id uuid NOT NULL REFERENCES team(id),
    -- Add the composite (team_id, game_id) FK once game exists.
    game_id uuid,
    kind text NOT NULL CHECK (btrim(kind) <> ''),
    dedupe_key text NOT NULL CHECK (btrim(dedupe_key) <> ''),
    payload jsonb,
    status text NOT NULL DEFAULT 'PENDING'
        CHECK (status IN ('PENDING', 'LEASED', 'SENDING', 'SENT', 'FAILED', 'UNKNOWN')),
    run_at timestamptz NOT NULL DEFAULT now(),
    lease_until timestamptz,
    attempts integer NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    last_error text,
    message_id bigint,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    CHECK ((status IN ('LEASED', 'SENDING')) = (lease_until IS NOT NULL)),
    CHECK (status NOT IN ('FAILED', 'UNKNOWN') OR last_error IS NOT NULL)
);

CREATE UNIQUE INDEX uq_delivery_key ON delivery_job (dedupe_key);
CREATE INDEX ix_delivery_due ON delivery_job (run_at, id) WHERE status = 'PENDING';
CREATE INDEX ix_delivery_lease ON delivery_job (lease_until) WHERE lease_until IS NOT NULL;
CREATE UNIQUE INDEX uq_delivery_active_team ON delivery_job (team_id)
    WHERE status IN ('LEASED', 'SENDING');

-- +goose Down
DROP TABLE delivery_job;
