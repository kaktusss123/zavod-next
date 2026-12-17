-- +goose Up
-- +goose StatementBegin
DROP TRIGGER IF EXISTS trg_stream_events_fts_delete;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_stream_events_fts_delete
AFTER DELETE ON stream_events
WHEN EXISTS (SELECT 1 FROM sessions WHERE id = OLD.session_id AND deleted_at IS NULL)
BEGIN
    DELETE FROM session_search_fts WHERE session_id = OLD.session_id AND seq = OLD.seq;
END;
-- +goose StatementEnd

-- +goose StatementBegin
DROP TRIGGER IF EXISTS trg_stream_events_fts_turn_done;
-- +goose StatementEnd

-- +goose StatementBegin
DELETE FROM session_search_fts
WHERE EXISTS (
    SELECT 1
    FROM stream_events se
    WHERE se.session_id = session_search_fts.session_id
      AND se.seq = session_search_fts.seq
      AND se.kind = 'turn'
      AND (
          COALESCE(json_extract(se.payload_json, '$.deliveryAttemptId'), '') <> ''
          OR COALESCE(json_extract(se.payload_json, '$.deliveryEvidence'), '') <> ''
          OR COALESCE(json_extract(se.payload_json, '$.deliveryState'), '') <> ''
      )
);
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_stream_events_fts_turn_done
AFTER INSERT ON stream_events
WHEN NEW.kind = 'turn'
  AND length(trim(COALESCE(NEW.turn_id, ''))) > 0
  AND json_extract(NEW.payload_json, '$.status') IN ('completed', 'interrupted', 'failed')
  AND COALESCE(json_extract(NEW.payload_json, '$.deliveryAttemptId'), '') = ''
  AND COALESCE(json_extract(NEW.payload_json, '$.deliveryEvidence'), '') = ''
  AND COALESCE(json_extract(NEW.payload_json, '$.deliveryState'), '') = ''
  AND EXISTS (SELECT 1 FROM sessions WHERE id = NEW.session_id AND deleted_at IS NULL)
  AND NOT EXISTS (
      SELECT 1
      FROM stream_events nd
      WHERE nd.session_id = NEW.session_id
        AND nd.stream_id = NEW.stream_id
        AND nd.turn_id = NEW.turn_id
        AND nd.kind = 'message'
        AND COALESCE(json_extract(nd.payload_json, '$.role'), 'assistant') = 'assistant'
        AND COALESCE(json_extract(nd.payload_json, '$.delta'), 0) = 0
        AND length(trim(COALESCE(json_extract(nd.payload_json, '$.text'), ''))) > 0
  )
BEGIN
    INSERT INTO session_search_fts (session_id, stream_id, seq, turn_id, role, content)
    SELECT
        NEW.session_id,
        NEW.stream_id,
        NEW.seq,
        NEW.turn_id,
        'assistant',
        body
    FROM (
        SELECT group_concat(txt, '') AS body
        FROM (
            SELECT COALESCE(json_extract(dm.payload_json, '$.text'), '') AS txt
            FROM stream_events dm
            WHERE dm.session_id = NEW.session_id
              AND dm.stream_id = NEW.stream_id
              AND dm.turn_id = NEW.turn_id
              AND dm.kind = 'message'
              AND COALESCE(json_extract(dm.payload_json, '$.role'), 'assistant') = 'assistant'
              AND COALESCE(json_extract(dm.payload_json, '$.delta'), 0) != 0
            ORDER BY dm.seq ASC
        )
    )
    WHERE length(trim(COALESCE(body, ''))) > 0;
END;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP TRIGGER IF EXISTS trg_stream_events_fts_turn_done;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_stream_events_fts_turn_done
AFTER INSERT ON stream_events
WHEN NEW.kind = 'turn'
  AND length(trim(COALESCE(NEW.turn_id, ''))) > 0
  AND json_extract(NEW.payload_json, '$.status') IN ('completed', 'interrupted', 'failed')
  AND EXISTS (SELECT 1 FROM sessions WHERE id = NEW.session_id AND deleted_at IS NULL)
  AND NOT EXISTS (
      SELECT 1
      FROM stream_events nd
      WHERE nd.session_id = NEW.session_id
        AND nd.stream_id = NEW.stream_id
        AND nd.turn_id = NEW.turn_id
        AND nd.kind = 'message'
        AND COALESCE(json_extract(nd.payload_json, '$.role'), 'assistant') = 'assistant'
        AND COALESCE(json_extract(nd.payload_json, '$.delta'), 0) = 0
        AND length(trim(COALESCE(json_extract(nd.payload_json, '$.text'), ''))) > 0
  )
BEGIN
    INSERT INTO session_search_fts (session_id, stream_id, seq, turn_id, role, content)
    SELECT
        NEW.session_id,
        NEW.stream_id,
        NEW.seq,
        NEW.turn_id,
        'assistant',
        body
    FROM (
        SELECT group_concat(txt, '') AS body
        FROM (
            SELECT COALESCE(json_extract(dm.payload_json, '$.text'), '') AS txt
            FROM stream_events dm
            WHERE dm.session_id = NEW.session_id
              AND dm.stream_id = NEW.stream_id
              AND dm.turn_id = NEW.turn_id
              AND dm.kind = 'message'
              AND COALESCE(json_extract(dm.payload_json, '$.role'), 'assistant') = 'assistant'
              AND COALESCE(json_extract(dm.payload_json, '$.delta'), 0) != 0
            ORDER BY dm.seq ASC
        )
    )
    WHERE length(trim(COALESCE(body, ''))) > 0;
END;
-- +goose StatementEnd

-- +goose StatementBegin
DROP TRIGGER IF EXISTS trg_stream_events_fts_delete;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_stream_events_fts_delete
AFTER DELETE ON stream_events
BEGIN
    DELETE FROM session_search_fts WHERE session_id = OLD.session_id AND seq = OLD.seq;
END;
-- +goose StatementEnd
