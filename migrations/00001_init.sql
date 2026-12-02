-- +goose Up
-- +goose StatementBegin

CREATE TABLE node_meta (
    id         INTEGER PRIMARY KEY CHECK (id = 1),
    node_id    TEXT    NOT NULL,
    node_epoch TEXT    NOT NULL,
    last_seq   INTEGER NOT NULL DEFAULT 0,
    created_at TEXT    NOT NULL
);

CREATE TABLE sessions (
    id                       TEXT    PRIMARY KEY,
    title                    TEXT    NOT NULL,
    harness                  TEXT    NOT NULL,
    native_session_id        TEXT    NOT NULL DEFAULT '',
    workspace_dir            TEXT    NOT NULL DEFAULT '',
    model_id                 TEXT    NOT NULL DEFAULT '',
    thinking_level           TEXT    NOT NULL DEFAULT '',
    permission_mode          TEXT    NOT NULL DEFAULT '',
    status                   TEXT    NOT NULL DEFAULT 'idle',
    queue_paused             INTEGER NOT NULL DEFAULT 0,
    active_launch_id         INTEGER NOT NULL DEFAULT 0,
    sandbox_restart_required INTEGER NOT NULL DEFAULT 0,
    archived_at              TEXT,
    deleted_at               TEXT,
    created_at               TEXT    NOT NULL,
    updated_at               TEXT    NOT NULL
);

CREATE TABLE runtime_leases (
    session_id        TEXT    PRIMARY KEY REFERENCES sessions(id) ON DELETE CASCADE,
    launch_attempt_id INTEGER NOT NULL,
    pid               INTEGER NOT NULL,
    pgid              INTEGER NOT NULL,
    started_at        TEXT    NOT NULL
);

CREATE TABLE session_projects (
    session_id         TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
    name               TEXT NOT NULL,
    canonical_path     TEXT NOT NULL,
    kind               TEXT NOT NULL,
    agent_kit_task_ref TEXT NOT NULL DEFAULT '',
    added_at           TEXT NOT NULL,
    PRIMARY KEY (session_id, name),
    UNIQUE (session_id, canonical_path)
);

CREATE TABLE streams (
    id                  TEXT PRIMARY KEY,
    session_id          TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
    parent_stream_id    TEXT NOT NULL DEFAULT '',
    parent_tool_call_id TEXT NOT NULL DEFAULT '',
    role                TEXT NOT NULL,
    title               TEXT NOT NULL DEFAULT '',
    harness             TEXT NOT NULL DEFAULT '',
    model_id            TEXT NOT NULL DEFAULT '',
    status              TEXT NOT NULL DEFAULT 'running',
    started_at          TEXT NOT NULL,
    finished_at         TEXT
);

CREATE INDEX idx_streams_session_id ON streams(session_id);

CREATE TABLE stream_events (
    seq          INTEGER PRIMARY KEY AUTOINCREMENT,
    session_id   TEXT    NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
    stream_id    TEXT    NOT NULL REFERENCES streams(id) ON DELETE CASCADE,
    turn_id      TEXT    NOT NULL DEFAULT '',
    kind         TEXT    NOT NULL,
    payload_json TEXT    NOT NULL,
    created_at   TEXT    NOT NULL
);

CREATE INDEX idx_stream_events_session_seq ON stream_events(session_id, seq);
CREATE INDEX idx_stream_events_stream_seq  ON stream_events(stream_id, seq);

CREATE TABLE queued_messages (
    id                TEXT    PRIMARY KEY,
    session_id        TEXT    NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
    position          INTEGER NOT NULL,
    intake_command_id TEXT    NOT NULL,
    version           INTEGER NOT NULL DEFAULT 1,
    text              TEXT    NOT NULL,
    attachments_json  TEXT    NOT NULL DEFAULT '[]',
    state             TEXT    NOT NULL,
    created_at        TEXT    NOT NULL,
    updated_at        TEXT    NOT NULL
);

CREATE INDEX idx_queued_messages_session_pos ON queued_messages(session_id, position);

CREATE TABLE dialogs (
    request_id   TEXT PRIMARY KEY,
    session_id   TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
    stream_id    TEXT NOT NULL REFERENCES streams(id) ON DELETE CASCADE,
    kind         TEXT NOT NULL,
    schema_json  TEXT NOT NULL DEFAULT '{}',
    payload_json TEXT NOT NULL DEFAULT '{}',
    state        TEXT NOT NULL,
    answer_json  TEXT,
    created_at   TEXT NOT NULL,
    resolved_at  TEXT
);

CREATE INDEX idx_dialogs_session_state ON dialogs(session_id, state);

CREATE TABLE command_receipts (
    command_id  TEXT NOT NULL,
    session_id  TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
    operation   TEXT NOT NULL,
    target_id   TEXT NOT NULL,
    body_hash   TEXT NOT NULL,
    result_json TEXT NOT NULL,
    created_at  TEXT NOT NULL,
    PRIMARY KEY (command_id, operation, target_id)
);

CREATE INDEX idx_command_receipts_lookup     ON command_receipts(command_id, operation, target_id);
CREATE INDEX idx_command_receipts_session_id ON command_receipts(session_id);

CREATE TABLE delivery_attempts (
    attempt_id     TEXT    PRIMARY KEY,
    session_id     TEXT    NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
    source_kind    TEXT    NOT NULL,
    source_id      TEXT    NOT NULL,
    source_version INTEGER NOT NULL DEFAULT 1,
    state          TEXT    NOT NULL,
    error_code     TEXT    NOT NULL DEFAULT '',
    created_at     TEXT    NOT NULL,
    finished_at    TEXT
);

CREATE INDEX idx_delivery_attempts_session_state ON delivery_attempts(session_id, state);

CREATE TABLE peer_invites (
    id          TEXT PRIMARY KEY,
    name        TEXT NOT NULL,
    token_hash  TEXT NOT NULL UNIQUE,
    expires_at  TEXT NOT NULL,
    created_at  TEXT NOT NULL,
    consumed_at TEXT
);

CREATE TABLE peers (
    peer_id         TEXT PRIMARY KEY,
    name            TEXT NOT NULL,
    role            TEXT NOT NULL,
    credential_hash TEXT NOT NULL UNIQUE,
    last_seen_at    TEXT,
    revoked_at      TEXT
);

CREATE TABLE auth_sessions (
    id           TEXT PRIMARY KEY,
    label        TEXT NOT NULL,
    token_hash   TEXT NOT NULL UNIQUE,
    created_at   TEXT NOT NULL,
    last_used_at TEXT NOT NULL,
    revoked_at   TEXT
);

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP TABLE IF EXISTS auth_sessions;
DROP TABLE IF EXISTS peers;
DROP TABLE IF EXISTS peer_invites;
DROP TABLE IF EXISTS delivery_attempts;
DROP TABLE IF EXISTS command_receipts;
DROP TABLE IF EXISTS dialogs;
DROP TABLE IF EXISTS queued_messages;
DROP TABLE IF EXISTS stream_events;
DROP TABLE IF EXISTS streams;
DROP TABLE IF EXISTS session_projects;
DROP TABLE IF EXISTS runtime_leases;
DROP TABLE IF EXISTS sessions;
DROP TABLE IF EXISTS node_meta;
-- +goose StatementEnd
