-- +goose Up
-- +goose StatementBegin

ALTER TABLE runtime_leases
    ADD COLUMN safe_through_seq INTEGER NOT NULL DEFAULT 0;

ALTER TABLE stream_events
    ADD COLUMN secret_tool_call_id TEXT NOT NULL DEFAULT '';

ALTER TABLE stream_events
    ADD COLUMN secret_uncertain_after_seq INTEGER NOT NULL DEFAULT -1;

CREATE INDEX idx_stream_events_secret_marks
    ON stream_events(session_id, seq)
    WHERE secret_tool_call_id <> '';

CREATE INDEX idx_stream_events_secret_uncertain_windows
    ON stream_events(session_id, seq)
    WHERE secret_uncertain_after_seq >= 0;

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DROP INDEX IF EXISTS idx_stream_events_secret_uncertain_windows;
DROP INDEX IF EXISTS idx_stream_events_secret_marks;

ALTER TABLE stream_events
    DROP COLUMN secret_uncertain_after_seq;

ALTER TABLE stream_events
    DROP COLUMN secret_tool_call_id;

ALTER TABLE runtime_leases
    DROP COLUMN safe_through_seq;

-- +goose StatementEnd
