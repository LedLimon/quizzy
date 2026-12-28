-- +goose Up
CREATE TABLE registration (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    team_id uuid NOT NULL,
    game_id uuid NOT NULL,
    member_id uuid,
    guest_name text,
    invited_by uuid,
    added_by uuid NOT NULL,
    status text NOT NULL CHECK (status IN ('MAIN', 'WAITLIST', 'LEFT')),
    queue_seq bigint NOT NULL CHECK (queue_seq > 0),
    joined_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    promoted_at timestamptz,
    left_at timestamptz,
    UNIQUE (team_id, game_id, id),
    FOREIGN KEY (team_id, game_id) REFERENCES game(team_id, id),
    FOREIGN KEY (team_id, member_id) REFERENCES team_member(team_id, id),
    FOREIGN KEY (team_id, invited_by) REFERENCES team_member(team_id, id),
    FOREIGN KEY (team_id, added_by) REFERENCES team_member(team_id, id),
    CHECK ((member_id IS NOT NULL AND guest_name IS NULL AND invited_by IS NULL)
        OR (member_id IS NULL AND guest_name IS NOT NULL AND guest_name ~ '[^[:space:]]')),
    CHECK ((status = 'LEFT') = (left_at IS NOT NULL)),
    CHECK (status <> 'WAITLIST' OR promoted_at IS NULL)
);

CREATE UNIQUE INDEX uq_live_member ON registration (game_id, member_id)
    WHERE member_id IS NOT NULL AND status IN ('MAIN', 'WAITLIST');
CREATE UNIQUE INDEX uq_game_queue ON registration (game_id, queue_seq);
CREATE INDEX ix_waiting_order ON registration (game_id, queue_seq) WHERE status = 'WAITLIST';
CREATE INDEX ix_personal ON registration (member_id, game_id) WHERE status IN ('MAIN', 'WAITLIST');
CREATE INDEX ix_registration_history ON registration (member_id, game_id, queue_seq DESC);

-- +goose Down
DROP TABLE registration;
