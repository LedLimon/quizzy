-- +goose Up
CREATE TABLE game_result (
    game_id uuid PRIMARY KEY,
    team_id uuid NOT NULL,
    score numeric CHECK (score >= 0 AND score < 'Infinity'::numeric),
    place integer CHECK (place >= 1),
    total_teams integer CHECK (total_teams >= 1),
    updated_by uuid NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    version bigint NOT NULL DEFAULT 1 CHECK (version BETWEEN 1 AND 9007199254740991),
    UNIQUE (team_id, game_id),
    FOREIGN KEY (team_id, game_id) REFERENCES game(team_id, id),
    FOREIGN KEY (team_id, updated_by) REFERENCES team_member(team_id, id),
    CHECK (place <= total_teams)
);

CREATE TABLE game_attendance (
    team_id uuid NOT NULL,
    game_id uuid NOT NULL,
    registration_id uuid NOT NULL,
    PRIMARY KEY (game_id, registration_id),
    FOREIGN KEY (team_id, game_id) REFERENCES game_result(team_id, game_id),
    FOREIGN KEY (team_id, game_id, registration_id) REFERENCES registration(team_id, game_id, id)
);

-- +goose Down
DROP TABLE game_attendance;
DROP TABLE game_result;
