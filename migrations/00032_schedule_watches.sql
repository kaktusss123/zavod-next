-- +goose Up
ALTER TABLE session_schedules ADD COLUMN watch TEXT NOT NULL DEFAULT '';
ALTER TABLE session_schedule_results ADD COLUMN watch_id TEXT NOT NULL DEFAULT '';
ALTER TABLE session_schedule_results ADD COLUMN signal TEXT NOT NULL DEFAULT '';
CREATE INDEX schedule_watch_signals ON session_schedule_results(watch_id, seq DESC) WHERE signal <> '';

-- +goose Down
DROP INDEX schedule_watch_signals;
ALTER TABLE session_schedule_results DROP COLUMN signal;
ALTER TABLE session_schedule_results DROP COLUMN watch_id;
ALTER TABLE session_schedules DROP COLUMN watch;
