-- +goose Up
-- Look up partial tool updates without scanning unrelated messages in a turn.
CREATE INDEX schedule_tool_history ON stream_events(stream_id, turn_id)
WHERE kind = 'tool_call' AND CASE WHEN json_valid(payload_json)
    THEN json_extract(payload_json, '$.name') IN ('zavod_schedules', 'zavod_schedule_change')
    ELSE 0 END;

-- +goose Down
DROP INDEX schedule_tool_history;
