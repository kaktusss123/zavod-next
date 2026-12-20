-- +goose Up
-- Find unread runs directly, then use analysis_turn for their latest event.
CREATE INDEX analysis_unread ON session_schedule_results(session_id, CAST(json_extract(result,'$.analysis.turnId') AS TEXT))
WHERE signal='changed' AND json_extract(result,'$.analysis.turnId') IS NOT NULL;

-- +goose Down
DROP INDEX analysis_unread;
