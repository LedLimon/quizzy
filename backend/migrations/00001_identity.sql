-- +goose Up
CREATE TABLE app_user (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    telegram_user_id bigint NOT NULL UNIQUE,
    name text NOT NULL,
    username text,
    can_dm boolean NOT NULL DEFAULT false,
    version bigint NOT NULL DEFAULT 1,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE team (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    chat_id bigint NOT NULL UNIQUE,
    public_key text NOT NULL UNIQUE,
    name text NOT NULL,
    city text NOT NULL DEFAULT 'Санкт-Петербург',
    time_zone text NOT NULL DEFAULT 'Europe/Moscow',
    status text NOT NULL DEFAULT 'ACTIVE',
    schedule_revision bigint NOT NULL DEFAULT 0,
    version bigint NOT NULL DEFAULT 1,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE team_member (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    team_id uuid NOT NULL REFERENCES team(id),
    user_id uuid NOT NULL REFERENCES app_user(id),
    role text NOT NULL DEFAULT 'PLAYER' CHECK (role IN ('PLAYER', 'CAPTAIN', 'ADMIN')),
    display_name text NOT NULL,
    active boolean NOT NULL DEFAULT true,
    verified_at timestamptz NOT NULL,
    version bigint NOT NULL DEFAULT 1,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (team_id, user_id)
);

CREATE INDEX team_member_user_id_idx ON team_member (user_id);

-- +goose Down
DROP TABLE team_member;
DROP TABLE team;
DROP TABLE app_user;
