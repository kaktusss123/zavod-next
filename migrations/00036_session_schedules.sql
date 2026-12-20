-- +goose Up
CREATE TABLE session_schedule_access (
    session_id TEXT PRIMARY KEY REFERENCES sessions(id) ON DELETE CASCADE,
    node_id TEXT NOT NULL,
    node_epoch TEXT NOT NULL,
    enabled INTEGER NOT NULL,
    background TEXT NOT NULL DEFAULT '',
    seq INTEGER NOT NULL
);

CREATE TABLE session_schedules (
    id TEXT PRIMARY KEY,
    session_id TEXT NOT NULL REFERENCES session_schedule_access(session_id) ON DELETE CASCADE,
    spec TEXT NOT NULL,
    state TEXT NOT NULL,
    watch TEXT NOT NULL DEFAULT '',
    playback TEXT NOT NULL DEFAULT '',
    due_at INTEGER NOT NULL,
    alert TEXT NOT NULL DEFAULT '',
    seq INTEGER NOT NULL
);
CREATE INDEX schedules_by_session ON session_schedules(session_id, seq DESC);
CREATE INDEX schedules_due ON session_schedules(due_at, id) WHERE state = 'active';

CREATE TABLE session_schedule_results (
    seq INTEGER PRIMARY KEY REFERENCES stream_events(seq) ON DELETE CASCADE,
    session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
    watch_id TEXT NOT NULL DEFAULT '',
    signal TEXT NOT NULL DEFAULT '',
    result TEXT NOT NULL
);
CREATE INDEX schedule_history ON session_schedule_results(session_id, seq DESC);

-- Look up partial tool updates without scanning unrelated messages in a turn.
CREATE INDEX schedule_tool_history ON stream_events(stream_id, turn_id)
WHERE kind = 'tool_call' AND CASE WHEN json_valid(payload_json)
    THEN json_extract(payload_json, '$.name') IN ('zavod_schedules', 'zavod_schedule_change')
    ELSE 0 END;

CREATE INDEX schedule_watch_signals ON session_schedule_results(watch_id, seq DESC) WHERE signal <> '';

CREATE INDEX schedule_turn ON stream_events(session_id,turn_id,seq) WHERE kind='turn';

-- Find unread runs directly, then use schedule_turn for their latest event.
CREATE INDEX schedule_unread ON session_schedule_results(session_id, CAST(json_extract(result,'$.execution.turnId') AS TEXT))
WHERE signal='changed' AND json_extract(result,'$.execution.turnId') IS NOT NULL;

CREATE TABLE session_playbooks (
    session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
    id TEXT NOT NULL,
    version INTEGER NOT NULL,
    name TEXT NOT NULL,
    instruction TEXT NOT NULL,
    PRIMARY KEY(session_id,id,version)
);
CREATE TABLE playbook_attempts (
    attempt_id TEXT PRIMARY KEY,
    rule_id TEXT NOT NULL REFERENCES session_schedules(id) ON DELETE CASCADE,
    charge INTEGER
);
CREATE INDEX playbook_budget ON playbook_attempts(rule_id, charge);

-- +goose Down
DROP TABLE playbook_attempts;
DROP TABLE session_playbooks;
DROP INDEX schedule_turn;
DROP INDEX schedule_tool_history;
DROP TABLE session_schedule_results;
DROP TABLE session_schedules;
DROP TABLE session_schedule_access;
