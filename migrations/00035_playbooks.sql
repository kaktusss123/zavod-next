-- +goose Up
CREATE TABLE session_playbooks (
    session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
    id TEXT NOT NULL,
    version INTEGER NOT NULL,
    name TEXT NOT NULL,
    instruction TEXT NOT NULL,
    PRIMARY KEY(session_id,id,version)
);
ALTER TABLE session_schedules ADD COLUMN playback TEXT NOT NULL DEFAULT '';
ALTER TABLE session_schedule_access ADD COLUMN background TEXT NOT NULL DEFAULT '';
CREATE TABLE playbook_attempts (
    attempt_id TEXT PRIMARY KEY,
    rule_id TEXT NOT NULL REFERENCES session_schedules(id) ON DELETE CASCADE,
    charge INTEGER
);
CREATE INDEX playbook_budget ON playbook_attempts(rule_id, charge);

-- +goose Down
DROP TABLE playbook_attempts;
ALTER TABLE session_schedule_access DROP COLUMN background;
ALTER TABLE session_schedules DROP COLUMN playback;
DROP TABLE session_playbooks;
