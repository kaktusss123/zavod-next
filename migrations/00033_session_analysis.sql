-- +goose Up
ALTER TABLE session_schedule_access ADD COLUMN analysis TEXT NOT NULL DEFAULT '';
CREATE INDEX analysis_turn ON stream_events(session_id,turn_id,seq) WHERE kind='turn';

-- +goose Down
DROP INDEX analysis_turn;
ALTER TABLE session_schedule_access DROP COLUMN analysis;
