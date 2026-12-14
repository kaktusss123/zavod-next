-- +goose Up
CREATE TABLE session_crq_exclusions (
    session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
    provider   TEXT NOT NULL,
    host       TEXT NOT NULL,
    repo_path  TEXT NOT NULL,
    number     INTEGER NOT NULL,
    PRIMARY KEY (session_id, provider, host, repo_path, number)
);

-- +goose Down
DROP TABLE session_crq_exclusions;
