-- +goose Up
-- Revisions are allocated from the existing team counter. Each publication
-- keeps its own target revision, which may lag the counter indefinitely.
CREATE TABLE publication (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    team_id uuid NOT NULL REFERENCES team(id),
    chat_id bigint,
    message_id bigint CHECK (message_id > 0),
    format text CHECK (format IN ('rich', 'text')),
    revision bigint NOT NULL CHECK (revision >= 0),
    rendered_revision bigint,
    content_hash bytea,
    last_success_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (team_id, id),
    UNIQUE (chat_id, message_id),
    CHECK (chat_id IS NOT NULL OR (message_id IS NULL AND format IS NULL))
);

ALTER TABLE game ADD COLUMN publication_id uuid,
    ADD FOREIGN KEY (team_id, publication_id) REFERENCES publication(team_id, id),
    ADD CHECK (status <> 'DRAFT' OR publication_id IS NULL);
CREATE INDEX ix_game_publication ON game(team_id, publication_id, starts_at, id)
    WHERE publication_id IS NOT NULL;

ALTER TABLE delivery_job ADD COLUMN publication_id uuid,
    ADD FOREIGN KEY (team_id, publication_id) REFERENCES publication(team_id, id),
    ADD CHECK (publication_id IS NULL OR kind = 'REFRESH_PIN');
CREATE INDEX ix_delivery_publication ON delivery_job(team_id, publication_id, status, created_at DESC)
    WHERE kind = 'REFRESH_PIN';

-- A manual check or a confirmed deletion can supersede an earlier SENT.
-- Keep unbound historical attempts unbound, even after a chat migration.
CREATE VIEW publication_message_history AS
    SELECT j.team_id, j.publication_id, j.id, a.chat_id, coalesce(j.message_id, 0) AS message_id,
        j.updated_at AS observed_at, false AS manual, true AS confirmed, j.pin_hash,
        CASE WHEN j.payload->>'revision' ~ '^[0-9]{1,18}$' THEN (j.payload->>'revision')::bigint END AS revision
    FROM delivery_job j LEFT JOIN delivery_attempt a ON a.job_id=j.id AND a.attempt=j.attempts
    WHERE j.kind='REFRESH_PIN' AND j.status='SENT'
    UNION ALL
    SELECT j.team_id, j.publication_id, j.id, a.checked_chat_id, a.checked_message_id,
        a.checked_at, true, false, NULL, NULL
    FROM delivery_job j JOIN delivery_attempt a ON a.job_id=j.id
    WHERE j.kind='REFRESH_PIN' AND a.checked_at IS NOT NULL
    UNION ALL
    SELECT j.team_id, j.publication_id, j.id, a.chat_id, a.pin_message_id,
        a.pin_observed_at, false, false, NULL, NULL
    FROM delivery_job j JOIN delivery_attempt a ON a.job_id=j.id
    WHERE j.kind='REFRESH_PIN' AND a.pin_observed_at IS NOT NULL;

-- The former team-wide post is one legacy publication, including its
-- archived games. Never infer a new post per game or enqueue a send.
INSERT INTO publication(team_id, chat_id, message_id, revision, rendered_revision, content_hash, last_success_at)
SELECT t.id, h.chat_id, CASE WHEN h.chat_id IS NOT NULL AND h.message_id > 0 THEN h.message_id END,
    t.schedule_revision, h.revision, h.pin_hash, CASE WHEN h.confirmed THEN h.observed_at END
FROM team t LEFT JOIN LATERAL (
    SELECT * FROM publication_message_history WHERE team_id=t.id ORDER BY observed_at DESC, id LIMIT 1
) h ON true
WHERE EXISTS (SELECT FROM game WHERE team_id=t.id AND status <> 'DRAFT');

-- Goose holds the table lock for this transaction. Backfill just the new
-- reference on frozen rows, then restore the archive guard before commit.
ALTER TABLE game DISABLE TRIGGER protect_frozen_game;
UPDATE game g SET publication_id=p.id FROM publication p
WHERE g.team_id=p.team_id AND g.status <> 'DRAFT';
ALTER TABLE game ENABLE TRIGGER protect_frozen_game;
UPDATE delivery_job j SET publication_id=p.id FROM publication p
WHERE j.team_id=p.team_id AND j.kind='REFRESH_PIN';

-- Job leases, retries and UNKNOWN are authoritative. Derive the visible
-- delivery status without maintaining a second mutable queue state.
CREATE VIEW publication_delivery AS
    SELECT p.*, t.bot_can_send AND t.status='ACTIVE' AS can_send,
        CASE WHEN u.id IS NOT NULL THEN 'UNKNOWN'
             WHEN j.status IN ('PENDING','LEASED','SENDING') THEN 'PENDING'
             WHEN j.status='FAILED' THEN 'FAILED'
             WHEN p.chat_id=t.chat_id AND p.message_id IS NOT NULL AND p.rendered_revision=p.revision
                 THEN 'DELIVERED'
             ELSE 'FAILED' END AS status,
        u.id AS review_job_id, u.attempts AS review_attempt, u.chat_id AS attempted_chat_id
    FROM publication p JOIN team t ON t.id=p.team_id
    LEFT JOIN LATERAL (
        SELECT d.id, d.attempts, a.chat_id FROM delivery_job d
        LEFT JOIN delivery_attempt a ON a.job_id=d.id AND a.attempt=d.attempts
        WHERE d.team_id=p.team_id AND d.publication_id=p.id AND d.kind='REFRESH_PIN' AND d.status='UNKNOWN'
        ORDER BY d.created_at, d.id LIMIT 1
    ) u ON true
    LEFT JOIN LATERAL (
        SELECT status FROM delivery_job WHERE team_id=p.team_id AND publication_id=p.id AND kind='REFRESH_PIN'
            AND payload->>'revision'=p.revision::text AND status<>'SUPERSEDED'
        ORDER BY created_at DESC, updated_at DESC, id LIMIT 1
    ) j ON true;

-- +goose Down
DROP VIEW publication_delivery;
DROP VIEW publication_message_history;
ALTER TABLE delivery_job DROP COLUMN publication_id;
ALTER TABLE game DROP COLUMN publication_id;
DROP TABLE publication;
