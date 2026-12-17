-- +goose Up
-- +goose StatementBegin

CREATE TABLE session_harness_threads (
    session_id        TEXT    NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
    harness           TEXT    NOT NULL,
    native_session_id TEXT    NOT NULL DEFAULT '',
    last_seen_seq     INTEGER NOT NULL DEFAULT 0,
    updated_at        TEXT    NOT NULL,
    PRIMARY KEY (session_id, harness)
);

INSERT OR IGNORE INTO session_harness_threads (
    session_id,
    harness,
    native_session_id,
    last_seen_seq,
    updated_at
)
SELECT
    s.id,
    s.harness,
    s.native_session_id,
    COALESCE((SELECT MAX(se.seq) FROM stream_events se WHERE se.session_id = s.id), 0),
    s.updated_at
FROM sessions s
WHERE s.deleted_at IS NULL
  AND s.native_session_id <> '';

ALTER TABLE sessions
    ADD COLUMN pending_handoff_path TEXT NOT NULL DEFAULT '';

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

ALTER TABLE sessions
    DROP COLUMN pending_handoff_path;

DROP TABLE IF EXISTS session_harness_threads;

-- +goose StatementEnd
