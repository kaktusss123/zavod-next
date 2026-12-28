-- +goose Up
-- A late outcome must find its run even after the notification was dismissed.
-- Keep the smaller unread index for the sidebar.
CREATE INDEX schedule_turn_history ON session_schedule_results(CAST(json_extract(result,'$.execution.turnId') AS TEXT))
WHERE json_extract(result,'$.execution.turnId') IS NOT NULL;

-- +goose Down
DROP INDEX schedule_turn_history;
