-- +goose Up
ALTER TABLE team_member ADD CONSTRAINT team_member_team_id_id_key UNIQUE (team_id, id);

CREATE TABLE team_settings (
    team_id uuid PRIMARY KEY REFERENCES team(id),
    min_to_book integer NOT NULL DEFAULT 4,
    capacity integer NOT NULL DEFAULT 8,
    waitlist_enabled boolean NOT NULL DEFAULT true,
    deadline_minutes_before_start integer CHECK (deadline_minutes_before_start > 0),
    reminders jsonb NOT NULL DEFAULT '{"localTime":"12:00","dayBefore":false,"twoHoursBefore":false}'
        CHECK (jsonb_typeof(reminders) = 'object'),
    show_price boolean NOT NULL DEFAULT true,
    show_address boolean NOT NULL DEFAULT true,
    version bigint NOT NULL DEFAULT 1,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    CHECK (min_to_book >= 1 AND capacity >= min_to_book)
);

CREATE TABLE quiz_template (
    team_id uuid NOT NULL REFERENCES team(id),
    key text NOT NULL CHECK (btrim(key) <> ''),
    organizer text NOT NULL CHECK (btrim(organizer) <> ''),
    series text NOT NULL CHECK (btrim(series) <> ''),
    league text,
    favorite boolean NOT NULL DEFAULT false,
    captain_id uuid,
    defaults jsonb NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(defaults) = 'object'),
    version bigint NOT NULL DEFAULT 1,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (team_id, key),
    FOREIGN KEY (team_id, captain_id) REFERENCES team_member(team_id, id)
);

CREATE TABLE game (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    team_id uuid NOT NULL REFERENCES team(id),
    -- The catalog migration adds this FK. Game conditions are stored locally.
    catalog_event_id uuid,
    captain_id uuid,
    join_creator_id uuid,
    title text NOT NULL CHECK (btrim(title) <> ''),
    starts_at timestamptz NOT NULL,
    ends_at timestamptz,
    time_zone text NOT NULL CHECK (btrim(time_zone) <> ''),
    details jsonb NOT NULL CHECK (jsonb_typeof(details) = 'object'),
    organizer_limit integer CHECK (organizer_limit > 0),
    limit_correction_reason text,
    note text,
    min_to_book integer NOT NULL,
    capacity integer NOT NULL,
    waitlist_enabled boolean NOT NULL,
    reminders jsonb NOT NULL CHECK (jsonb_typeof(reminders) = 'object'),
    show_price boolean NOT NULL DEFAULT true,
    show_address boolean NOT NULL DEFAULT true,
    status text NOT NULL DEFAULT 'DRAFT' CHECK (status IN ('DRAFT', 'PUBLISHED', 'CANCELLED', 'FINISHED')),
    booking_status text NOT NULL DEFAULT 'NOT_REQUESTED'
        CHECK (booking_status IN ('NOT_REQUESTED', 'REQUESTED', 'CONFIRMED', 'DECLINED')),
    confirmed_seats integer CHECK (confirmed_seats > 0),
    booking_deadline_at timestamptz,
    booking_updated_at timestamptz,
    booking_updated_by uuid,
    next_seq bigint NOT NULL DEFAULT 1 CHECK (next_seq >= 1),
    version bigint NOT NULL DEFAULT 1 CHECK (version >= 1),
    roster_version bigint NOT NULL DEFAULT 0 CHECK (roster_version >= 0),
    timing_version bigint NOT NULL DEFAULT 1 CHECK (timing_version >= 1),
    threshold_cycle bigint NOT NULL DEFAULT 0 CHECK (threshold_cycle >= 0),
    roster_frozen_at timestamptz,
    roster_snapshot jsonb,
    archived_at timestamptz,
    cancellation_reason text,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (team_id, id),
    FOREIGN KEY (team_id, captain_id) REFERENCES team_member(team_id, id),
    FOREIGN KEY (team_id, join_creator_id) REFERENCES team_member(team_id, id),
    FOREIGN KEY (team_id, booking_updated_by) REFERENCES team_member(team_id, id),
    CHECK (min_to_book >= 1 AND capacity >= min_to_book
           AND (organizer_limit IS NULL OR capacity <= organizer_limit)),
    CHECK (ends_at > starts_at),
    CHECK (booking_deadline_at < starts_at),
    CHECK ((roster_frozen_at IS NULL) = (roster_snapshot IS NULL)),
    CHECK (jsonb_typeof(roster_snapshot) = 'object'),
    CHECK ((status IN ('CANCELLED', 'FINISHED')) = (archived_at IS NOT NULL)),
    CHECK (archived_at IS NULL OR roster_frozen_at IS NOT NULL)
);

CREATE UNIQUE INDEX uq_team_event ON game (team_id, catalog_event_id)
    WHERE catalog_event_id IS NOT NULL AND status IN ('DRAFT', 'PUBLISHED');
CREATE INDEX ix_game_schedule ON game (team_id, starts_at, id)
    WHERE status IN ('DRAFT', 'PUBLISHED');
CREATE INDEX ix_game_archive ON game (team_id, starts_at DESC, id DESC)
    WHERE status IN ('CANCELLED', 'FINISHED');

CREATE TABLE captain_task (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    team_id uuid NOT NULL REFERENCES team(id),
    game_id uuid,
    assignee_id uuid,
    kind text NOT NULL CHECK (btrim(kind) <> ''),
    status text NOT NULL DEFAULT 'OPEN' CHECK (status IN ('OPEN', 'DONE', 'DISMISSED')),
    reason_key text NOT NULL CHECK (btrim(reason_key) <> ''),
    data jsonb NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(data) = 'object'),
    due_at timestamptz,
    version bigint NOT NULL DEFAULT 1,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (team_id, reason_key),
    FOREIGN KEY (team_id, game_id) REFERENCES game(team_id, id),
    FOREIGN KEY (team_id, assignee_id) REFERENCES team_member(team_id, id)
);

CREATE INDEX ix_captain_task_open ON captain_task (team_id, game_id, assignee_id)
    WHERE status = 'OPEN';

CREATE TABLE command_result (
    user_id uuid NOT NULL REFERENCES app_user(id),
    team_id uuid NOT NULL REFERENCES team(id),
    operation text NOT NULL,
    key uuid NOT NULL,
    fingerprint bytea NOT NULL,
    response jsonb,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, team_id, operation, key),
    FOREIGN KEY (team_id, user_id) REFERENCES team_member(team_id, user_id)
);

-- +goose Down
DROP TABLE command_result;
DROP TABLE captain_task;
DROP TABLE game;
DROP TABLE quiz_template;
DROP TABLE team_settings;
ALTER TABLE team_member DROP CONSTRAINT team_member_team_id_id_key;
