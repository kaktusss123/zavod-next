-- +goose Up
CREATE TABLE session_tasks (
    session_id  TEXT PRIMARY KEY REFERENCES sessions(id) ON DELETE CASCADE,
    task_key    TEXT NOT NULL,
    task_title  TEXT NOT NULL DEFAULT '',
    task_url    TEXT NOT NULL DEFAULT '',
    task_source TEXT NOT NULL DEFAULT 'manual',
    updated_at  TEXT NOT NULL
);

-- +goose Down
DROP TABLE IF EXISTS session_tasks;
