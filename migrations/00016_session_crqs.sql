-- +goose Up
CREATE TABLE session_crqs (
    session_id   TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
    provider     TEXT NOT NULL,
    host         TEXT NOT NULL,
    repo_path    TEXT NOT NULL,
    number       INTEGER NOT NULL,
    project_name TEXT NOT NULL DEFAULT '',
    branch       TEXT NOT NULL DEFAULT '',
    title        TEXT NOT NULL DEFAULT '',
    url          TEXT NOT NULL DEFAULT '',
    state        TEXT NOT NULL DEFAULT 'unknown',
    ci_state     TEXT NOT NULL DEFAULT 'unknown',
    ci_url       TEXT NOT NULL DEFAULT '',
    ci_run_id    TEXT NOT NULL DEFAULT '',
    source       TEXT NOT NULL DEFAULT 'event',
    updated_at   TEXT NOT NULL,
    PRIMARY KEY (session_id, provider, host, repo_path, number)
);

CREATE INDEX idx_session_crqs_session ON session_crqs(session_id);

-- +goose Down
DROP INDEX IF EXISTS idx_session_crqs_session;
DROP TABLE IF EXISTS session_crqs;
