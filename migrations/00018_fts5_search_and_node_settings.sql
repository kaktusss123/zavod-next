-- +goose Up
-- +goose StatementBegin

CREATE TABLE IF NOT EXISTS node_settings (
    id            INTEGER PRIMARY KEY CHECK (id = 1),
    version       INTEGER NOT NULL DEFAULT 1,
    settings_json TEXT    NOT NULL DEFAULT '{}',
    updated_at    TEXT    NOT NULL
);

CREATE VIRTUAL TABLE IF NOT EXISTS session_search_fts USING fts5(
    session_id UNINDEXED,
    stream_id  UNINDEXED,
    seq        UNINDEXED,
    turn_id    UNINDEXED,
    role       UNINDEXED,
    content,
    tokenize = 'unicode61 remove_diacritics 2'
);

INSERT INTO session_search_fts (session_id, stream_id, seq, turn_id, role, content)
SELECT s.id, '', 0, '', 'title', s.title
FROM sessions s
WHERE s.deleted_at IS NULL AND length(trim(s.title)) > 0;

INSERT INTO session_search_fts (session_id, stream_id, seq, turn_id, role, content)
SELECT
    se.session_id,
    se.stream_id,
    se.seq,
    se.turn_id,
    COALESCE(json_extract(se.payload_json, '$.role'), 'assistant'),
    json_extract(se.payload_json, '$.text')
FROM stream_events se
JOIN sessions s ON s.id = se.session_id
WHERE s.deleted_at IS NULL
  AND se.kind = 'message'
  AND COALESCE(json_extract(se.payload_json, '$.delta'), 0) = 0
  AND length(trim(COALESCE(json_extract(se.payload_json, '$.text'), ''))) > 0;

INSERT INTO session_search_fts (session_id, stream_id, seq, turn_id, role, content)
SELECT
    tc.session_id,
    tc.stream_id,
    tc.seq,
    tc.turn_id,
    'assistant',
    (
        SELECT group_concat(txt, '')
        FROM (
            SELECT COALESCE(json_extract(dm.payload_json, '$.text'), '') AS txt
            FROM stream_events dm
            WHERE dm.session_id = tc.session_id
              AND dm.stream_id = tc.stream_id
              AND dm.turn_id = tc.turn_id
              AND dm.kind = 'message'
              AND COALESCE(json_extract(dm.payload_json, '$.role'), 'assistant') = 'assistant'
              AND COALESCE(json_extract(dm.payload_json, '$.delta'), 0) != 0
            ORDER BY dm.seq ASC
        )
    ) AS body
FROM stream_events tc
JOIN sessions s ON s.id = tc.session_id
WHERE s.deleted_at IS NULL
  AND tc.kind = 'turn'
  AND length(trim(COALESCE(tc.turn_id, ''))) > 0
  AND json_extract(tc.payload_json, '$.status') IN ('completed', 'interrupted', 'failed')
  AND NOT EXISTS (
      SELECT 1
      FROM stream_events nd
      WHERE nd.session_id = tc.session_id
        AND nd.stream_id = tc.stream_id
        AND nd.turn_id = tc.turn_id
        AND nd.kind = 'message'
        AND COALESCE(json_extract(nd.payload_json, '$.role'), 'assistant') = 'assistant'
        AND COALESCE(json_extract(nd.payload_json, '$.delta'), 0) = 0
        AND length(trim(COALESCE(json_extract(nd.payload_json, '$.text'), ''))) > 0
  )
  AND length(trim(COALESCE((
      SELECT group_concat(txt, '')
      FROM (
          SELECT COALESCE(json_extract(dm.payload_json, '$.text'), '') AS txt
          FROM stream_events dm
          WHERE dm.session_id = tc.session_id
            AND dm.stream_id = tc.stream_id
            AND dm.turn_id = tc.turn_id
            AND dm.kind = 'message'
            AND COALESCE(json_extract(dm.payload_json, '$.role'), 'assistant') = 'assistant'
            AND COALESCE(json_extract(dm.payload_json, '$.delta'), 0) != 0
          ORDER BY dm.seq ASC
      )
  ), ''))) > 0;

-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_sessions_fts_insert
AFTER INSERT ON sessions
WHEN NEW.deleted_at IS NULL AND length(trim(NEW.title)) > 0
BEGIN
    INSERT INTO session_search_fts (session_id, stream_id, seq, turn_id, role, content)
    VALUES (NEW.id, '', 0, '', 'title', NEW.title);
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_sessions_fts_update_delete
AFTER UPDATE OF deleted_at ON sessions
WHEN NEW.deleted_at IS NOT NULL
BEGIN
    DELETE FROM session_search_fts WHERE session_id = OLD.id;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_sessions_fts_update_title
AFTER UPDATE OF title ON sessions
WHEN NEW.deleted_at IS NULL AND OLD.title != NEW.title
BEGIN
    DELETE FROM session_search_fts WHERE session_id = OLD.id AND role = 'title' AND seq = 0;
    INSERT INTO session_search_fts (session_id, stream_id, seq, turn_id, role, content)
    SELECT NEW.id, '', 0, '', 'title', NEW.title
    WHERE length(trim(NEW.title)) > 0;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_sessions_fts_delete
AFTER DELETE ON sessions
BEGIN
    DELETE FROM session_search_fts WHERE session_id = OLD.id;
END;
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
CREATE TRIGGER IF NOT EXISTS trg_stream_events_fts_delete
AFTER DELETE ON stream_events
BEGIN
    DELETE FROM session_search_fts WHERE session_id = OLD.session_id AND seq = OLD.seq;
END;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP TRIGGER IF EXISTS trg_stream_events_fts_delete;
DROP TRIGGER IF EXISTS trg_stream_events_fts_turn_done;
DROP TRIGGER IF EXISTS trg_stream_events_fts_insert;
DROP TRIGGER IF EXISTS trg_sessions_fts_delete;
DROP TRIGGER IF EXISTS trg_sessions_fts_update_title;
DROP TRIGGER IF EXISTS trg_sessions_fts_update_delete;
DROP TRIGGER IF EXISTS trg_sessions_fts_insert;
DROP TABLE IF EXISTS session_search_fts;
DROP TABLE IF EXISTS node_settings;
-- +goose StatementEnd
