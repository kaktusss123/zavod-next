-- +goose Up
-- A late outcome must find its run even after the notification was dismissed.
CREATE INDEX schedule_turn_history ON session_schedule_results(CAST(json_extract(result,'$.execution.turnId') AS TEXT))
WHERE json_extract(result,'$.execution.turnId') IS NOT NULL;

-- A run blocked before intake has no turn ID but still needs attention.
DROP INDEX schedule_unread;
CREATE INDEX schedule_unread ON session_schedule_results(session_id, seq DESC)
WHERE signal='changed' AND json_extract(result,'$.execution') IS NOT NULL;

-- +goose Down
DROP INDEX schedule_unread;
CREATE INDEX schedule_unread ON session_schedule_results(session_id, CAST(json_extract(result,'$.execution.turnId') AS TEXT))
WHERE signal='changed' AND json_extract(result,'$.execution.turnId') IS NOT NULL;
DROP INDEX schedule_turn_history;
