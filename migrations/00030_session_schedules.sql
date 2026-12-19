-- +goose Up
CREATE TABLE session_schedule_access (
    session_id TEXT PRIMARY KEY REFERENCES sessions(id) ON DELETE CASCADE,
    node_id TEXT NOT NULL,
    node_epoch TEXT NOT NULL,
    enabled INTEGER NOT NULL,
    seq INTEGER NOT NULL
);

CREATE TABLE session_schedules (
    id TEXT PRIMARY KEY,
    session_id TEXT NOT NULL REFERENCES session_schedule_access(session_id) ON DELETE CASCADE,
    spec TEXT NOT NULL,
    state TEXT NOT NULL,
    due_at INTEGER NOT NULL,
    alert TEXT NOT NULL DEFAULT '',
    seq INTEGER NOT NULL
);
CREATE INDEX schedules_by_session ON session_schedules(session_id, seq DESC);
CREATE INDEX schedules_due ON session_schedules(due_at, id) WHERE state = 'active';

CREATE TABLE session_schedule_results (
    seq INTEGER PRIMARY KEY REFERENCES stream_events(seq) ON DELETE CASCADE,
    session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
    result TEXT NOT NULL
);
CREATE INDEX schedule_history ON session_schedule_results(session_id, seq DESC);

-- +goose Down
DROP TABLE session_schedule_results;
DROP TABLE session_schedules;
DROP TABLE session_schedule_access;
