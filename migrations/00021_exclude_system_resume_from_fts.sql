-- +goose Up
-- +goose StatementBegin
DROP TRIGGER IF EXISTS trg_stream_events_fts_insert;
-- +goose StatementEnd

-- +goose StatementBegin
DELETE FROM session_search_fts
WHERE EXISTS (
    SELECT 1
    FROM stream_events se
    WHERE se.session_id = session_search_fts.session_id
      AND se.seq = session_search_fts.seq
      AND se.kind = 'message'
      AND COALESCE(json_extract(se.payload_json, '$.origin'), '') = 'update_resume'
);
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_stream_events_fts_insert
AFTER INSERT ON stream_events
WHEN NEW.kind = 'message'
  AND COALESCE(json_extract(NEW.payload_json, '$.delta'), 0) = 0
  AND COALESCE(json_extract(NEW.payload_json, '$.origin'), '') <> 'update_resume'
  AND length(trim(COALESCE(json_extract(NEW.payload_json, '$.text'), ''))) > 0
  AND EXISTS (SELECT 1 FROM sessions WHERE id = NEW.session_id AND deleted_at IS NULL)
BEGIN
    INSERT INTO session_search_fts (session_id, stream_id, seq, turn_id, role, content)
    VALUES (
        NEW.session_id,
        NEW.stream_id,
        NEW.seq,
        NEW.turn_id,
        COALESCE(json_extract(NEW.payload_json, '$.role'), 'assistant'),
        json_extract(NEW.payload_json, '$.text')
    );
END;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP TRIGGER IF EXISTS trg_stream_events_fts_insert;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_stream_events_fts_insert
AFTER INSERT ON stream_events
WHEN NEW.kind = 'message'
  AND COALESCE(json_extract(NEW.payload_json, '$.delta'), 0) = 0
  AND length(trim(COALESCE(json_extract(NEW.payload_json, '$.text'), ''))) > 0
  AND EXISTS (SELECT 1 FROM sessions WHERE id = NEW.session_id AND deleted_at IS NULL)
BEGIN
    INSERT INTO session_search_fts (session_id, stream_id, seq, turn_id, role, content)
    VALUES (
        NEW.session_id,
        NEW.stream_id,
        NEW.seq,
        NEW.turn_id,
        COALESCE(json_extract(NEW.payload_json, '$.role'), 'assistant'),
        json_extract(NEW.payload_json, '$.text')
    );
END;
-- +goose StatementEnd
