-- +goose Up
CREATE TABLE import_run (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    provider text NOT NULL,
    city text NOT NULL,
    time_zone text NOT NULL,
    from_inclusive timestamptz NOT NULL,
    to_exclusive timestamptz NOT NULL CHECK (to_exclusive > from_inclusive),
    started_at timestamptz NOT NULL,
    finished_at timestamptz,
    status text NOT NULL CHECK (status IN ('RUNNING','OK','PARTIAL','EMPTY','FAILED','STALE')),
    found integer NOT NULL DEFAULT 0,
    changed integer NOT NULL DEFAULT 0,
    problems integer NOT NULL DEFAULT 0,
    read_at timestamptz,
    sources jsonb NOT NULL DEFAULT '[]',
    warnings jsonb NOT NULL DEFAULT '[]',
    CHECK ((status = 'RUNNING') = (finished_at IS NULL))
);
CREATE INDEX ix_import_latest ON import_run (provider, city, started_at DESC);
CREATE UNIQUE INDEX uq_import_running ON import_run (provider, city) WHERE status = 'RUNNING';

CREATE TABLE catalog_event (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    city text NOT NULL,
    time_zone text NOT NULL,
    starts_at timestamptz NOT NULL,
    data jsonb NOT NULL CHECK (jsonb_typeof(data) = 'object'),
    version bigint NOT NULL DEFAULT 1,
    status text NOT NULL DEFAULT 'ACTIVE' CHECK (status IN ('ACTIVE','CHECK_REQUIRED','CANCELLED')),
    ambiguous_with uuid[] NOT NULL DEFAULT '{}',
    stale boolean NOT NULL DEFAULT false,
    missing boolean NOT NULL DEFAULT false,
    conflicting boolean NOT NULL DEFAULT false
);
CREATE INDEX ix_catalog_window ON catalog_event (city, starts_at);

-- 00002 already guarantees one draft or publication per team and event.
ALTER TABLE game ADD CONSTRAINT game_catalog_fk FOREIGN KEY (catalog_event_id) REFERENCES catalog_event(id);

CREATE TABLE source_event (
    provider text NOT NULL,
    external_key text NOT NULL,
    PRIMARY KEY (provider, external_key),
    catalog_event_id uuid NOT NULL REFERENCES catalog_event(id),
    UNIQUE (catalog_event_id, provider),
    direct boolean NOT NULL,
    starts_at timestamptz NOT NULL,
    data jsonb NOT NULL CHECK (jsonb_typeof(data) = 'object'),
    fingerprint bytea NOT NULL,
    version bigint NOT NULL DEFAULT 1,
    sources jsonb NOT NULL,
    observed_at timestamptz NOT NULL,
    stale_at timestamptz NOT NULL,
    missing_since timestamptz,
    partial boolean NOT NULL,
    last_run_id uuid NOT NULL REFERENCES import_run(id)
);

-- Keep the evidence for each change, including a return to a previous value.
CREATE TABLE source_event_version (
    provider text NOT NULL,
    external_key text NOT NULL,
    version bigint NOT NULL,
    PRIMARY KEY (provider, external_key, version),
    FOREIGN KEY (provider, external_key) REFERENCES source_event(provider, external_key),
    run_id uuid NOT NULL REFERENCES import_run(id),
    observed_at timestamptz NOT NULL,
    sources jsonb NOT NULL,
    data jsonb NOT NULL,
    fingerprint bytea NOT NULL
);

-- +goose Down
DROP TABLE source_event_version;
DROP TABLE source_event;
ALTER TABLE game DROP CONSTRAINT game_catalog_fk;
DROP TABLE catalog_event;
DROP TABLE import_run;
