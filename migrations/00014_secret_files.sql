-- +goose Up
-- +goose StatementBegin

CREATE TABLE secret_files (
    id TEXT PRIMARY KEY NOT NULL,
    session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    source_kind TEXT NOT NULL,
    source_ref TEXT NOT NULL DEFAULT '',
    storage_name TEXT NOT NULL UNIQUE,
    size_bytes INTEGER NOT NULL,
    keep_until_deleted INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL,
    expires_at TEXT
);

CREATE INDEX idx_secret_files_session
    ON secret_files(session_id, created_at DESC, id DESC);

CREATE INDEX idx_secret_files_expires
    ON secret_files(expires_at)
    WHERE expires_at IS NOT NULL;

ALTER TABLE queued_messages
    ADD COLUMN secret_files_json TEXT NOT NULL DEFAULT '[]';

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

ALTER TABLE queued_messages
    DROP COLUMN secret_files_json;

DROP INDEX IF EXISTS idx_secret_files_expires;
DROP INDEX IF EXISTS idx_secret_files_session;
DROP TABLE IF EXISTS secret_files;

-- +goose StatementEnd
