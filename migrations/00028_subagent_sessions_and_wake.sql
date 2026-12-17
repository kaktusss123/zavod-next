-- +goose Up
-- +goose StatementBegin
ALTER TABLE sessions ADD COLUMN kind TEXT NOT NULL DEFAULT 'user';
ALTER TABLE sessions ADD COLUMN parent_node_id TEXT NOT NULL DEFAULT '';
ALTER TABLE sessions ADD COLUMN parent_session_id TEXT NOT NULL DEFAULT '';
ALTER TABLE sessions ADD COLUMN subagent_depth INTEGER NOT NULL DEFAULT 0;

CREATE INDEX idx_sessions_kind_parent
    ON sessions(kind, parent_session_id)
    WHERE deleted_at IS NULL;

ALTER TABLE streams ADD COLUMN target_node_id TEXT NOT NULL DEFAULT '';
ALTER TABLE streams ADD COLUMN target_session_id TEXT NOT NULL DEFAULT '';
ALTER TABLE streams ADD COLUMN has_pending_dialog INTEGER NOT NULL DEFAULT 0;
ALTER TABLE streams ADD COLUMN wake_delivered_turn_id TEXT NOT NULL DEFAULT '';

CREATE INDEX idx_streams_running_external
    ON streams(status, target_session_id)
    WHERE role = 'subagent' AND target_session_id <> '';

ALTER TABLE queued_messages ADD COLUMN origin TEXT NOT NULL DEFAULT '';

DROP VIEW shell_session_summaries;

CREATE VIEW shell_session_summaries AS
SELECT
    s.id,
    s.title,
    s.harness,
    s.status,
    s.kind,
    s.parent_session_id,
    s.queue_paused,
    s.archived_at,
    sn.snoozed_until,
    CAST(COALESCE(sn.snooze_indefinite, 0) AS INTEGER) AS snooze_indefinite,
    s.created_at,
    s.updated_at,
    CAST(
        CASE WHEN s.status_changed_at != '' THEN s.status_changed_at ELSE s.updated_at END
    AS TEXT) AS status_changed_at,
    CAST(
        CASE WHEN EXISTS (
            SELECT 1 FROM delivery_attempts da WHERE da.session_id = s.id AND da.state = 'uncertain'
        ) OR EXISTS (
            SELECT 1 FROM queued_messages qm WHERE qm.session_id = s.id AND qm.state = 'uncertain'
        ) OR EXISTS (
            SELECT 1 FROM dialogs d WHERE d.session_id = s.id AND d.state = 'uncertain'
        ) THEN 1 ELSE 0 END
    AS INTEGER) AS has_uncertain,
    CAST((SELECT COUNT(*) FROM dialogs d WHERE d.session_id = s.id AND d.state = 'pending') AS INTEGER) AS pending_dialogs_count,
    CAST((SELECT COUNT(*) FROM queued_messages qm WHERE qm.session_id = s.id) AS INTEGER) AS queued_count,
    CAST(COALESCE((SELECT MAX(se.seq) FROM stream_events se WHERE se.session_id = s.id), 0) AS INTEGER) AS archive_revision,
    CAST(
        CASE WHEN EXISTS (
            SELECT 1 FROM dialogs d WHERE d.session_id = s.id AND d.state IN ('pending', 'answering')
        ) THEN 1 ELSE 0 END
    AS INTEGER) AS has_live_dialog,
    CAST(
        CASE WHEN EXISTS (
            SELECT 1 FROM delivery_attempts da WHERE da.session_id = s.id AND da.state = 'dispatching'
        ) OR EXISTS (
            SELECT 1 FROM queued_messages qm WHERE qm.session_id = s.id AND qm.state = 'dispatching'
        ) THEN 1 ELSE 0 END
    AS INTEGER) AS has_dispatching,
    CAST(
        CASE WHEN EXISTS (
            SELECT 1 FROM queued_messages qm WHERE qm.session_id = s.id AND qm.state = 'queued'
        ) THEN 1 ELSE 0 END
    AS INTEGER) AS has_queued_message,
    CAST(
        CASE WHEN EXISTS (
            SELECT 1 FROM queued_messages qm WHERE qm.session_id = s.id AND qm.state IN ('paused', 'blocked', 'oversized', 'uncertain')
        ) THEN 1 ELSE 0 END
    AS INTEGER) AS has_non_runnable_queue,
    CAST((SELECT COUNT(*) FROM session_projects sp WHERE sp.session_id = s.id) AS INTEGER) AS project_count,
    CAST(COALESCE((SELECT sp.name FROM session_projects sp WHERE sp.session_id = s.id ORDER BY sp.added_at ASC, sp.name ASC LIMIT 1), '') AS TEXT) AS first_project_name,
    CAST(COALESCE(rp.result_turn_id, '') AS TEXT) AS result_turn_id,
    CAST(COALESCE(rp.result_status, '') AS TEXT) AS result_status,
    CAST(COALESCE(rp.result_text, '') AS TEXT) AS result_text,
    CAST((SELECT COUNT(*) FROM streams st WHERE st.session_id = s.id AND st.role = 'subagent' AND st.status = 'running') AS INTEGER) AS running_subagents
FROM sessions s
LEFT JOIN session_result_projections rp ON rp.session_id = s.id
LEFT JOIN session_snoozes sn ON sn.session_id = s.id
WHERE s.deleted_at IS NULL;
-- +goose StatementEnd

-- +goose StatementBegin
DROP TRIGGER IF EXISTS trg_sessions_fts_insert;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_sessions_fts_insert
AFTER INSERT ON sessions
WHEN NEW.deleted_at IS NULL AND NEW.kind <> 'subagent' AND length(trim(NEW.title)) > 0
BEGIN
    INSERT INTO session_search_fts (session_id, stream_id, seq, turn_id, role, content)
    VALUES (NEW.id, '', 0, '', 'title', NEW.title);
END;
-- +goose StatementEnd

-- +goose StatementBegin
DROP TRIGGER IF EXISTS trg_sessions_fts_update_title;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_sessions_fts_update_title
AFTER UPDATE OF title ON sessions
WHEN NEW.deleted_at IS NULL AND NEW.kind <> 'subagent' AND OLD.title != NEW.title
BEGIN
    DELETE FROM session_search_fts WHERE session_id = OLD.id AND role = 'title' AND seq = 0;
    INSERT INTO session_search_fts (session_id, stream_id, seq, turn_id, role, content)
    SELECT NEW.id, '', 0, '', 'title', NEW.title
    WHERE length(trim(NEW.title)) > 0;
END;
-- +goose StatementEnd

-- +goose StatementBegin
DROP TRIGGER IF EXISTS trg_stream_events_fts_insert;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_stream_events_fts_insert
AFTER INSERT ON stream_events
WHEN NEW.kind = 'message'
  AND COALESCE(json_extract(NEW.payload_json, '$.delta'), 0) = 0
  AND COALESCE(json_extract(NEW.payload_json, '$.origin'), '') NOT IN ('update_resume', 'subagent_wake')
  AND length(trim(COALESCE(json_extract(NEW.payload_json, '$.text'), ''))) > 0
  AND EXISTS (SELECT 1 FROM sessions WHERE id = NEW.session_id AND deleted_at IS NULL AND kind <> 'subagent')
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
DROP TRIGGER IF EXISTS trg_stream_events_fts_turn_done;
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
  AND EXISTS (SELECT 1 FROM sessions WHERE id = NEW.session_id AND deleted_at IS NULL AND kind <> 'subagent')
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
WHEN EXISTS (SELECT 1 FROM sessions WHERE id = OLD.session_id AND deleted_at IS NULL AND kind <> 'subagent')
BEGIN
    DELETE FROM session_search_fts WHERE session_id = OLD.session_id AND seq = OLD.seq;
END;
-- +goose StatementEnd

-- +goose Down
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

-- +goose StatementBegin
DROP TRIGGER IF EXISTS trg_stream_events_fts_insert;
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

-- +goose StatementBegin
DROP TRIGGER IF EXISTS trg_sessions_fts_update_title;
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
DROP TRIGGER IF EXISTS trg_sessions_fts_insert;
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
DROP VIEW shell_session_summaries;

CREATE VIEW shell_session_summaries AS
SELECT
    s.id,
    s.title,
    s.harness,
    s.status,
    s.queue_paused,
    s.archived_at,
    sn.snoozed_until,
    CAST(COALESCE(sn.snooze_indefinite, 0) AS INTEGER) AS snooze_indefinite,
    s.created_at,
    s.updated_at,
    CAST(
        CASE WHEN s.status_changed_at != '' THEN s.status_changed_at ELSE s.updated_at END
    AS TEXT) AS status_changed_at,
    CAST(
        CASE WHEN EXISTS (
            SELECT 1 FROM delivery_attempts da WHERE da.session_id = s.id AND da.state = 'uncertain'
        ) OR EXISTS (
            SELECT 1 FROM queued_messages qm WHERE qm.session_id = s.id AND qm.state = 'uncertain'
        ) OR EXISTS (
            SELECT 1 FROM dialogs d WHERE d.session_id = s.id AND d.state = 'uncertain'
        ) THEN 1 ELSE 0 END
    AS INTEGER) AS has_uncertain,
    CAST((SELECT COUNT(*) FROM dialogs d WHERE d.session_id = s.id AND d.state = 'pending') AS INTEGER) AS pending_dialogs_count,
    CAST((SELECT COUNT(*) FROM queued_messages qm WHERE qm.session_id = s.id) AS INTEGER) AS queued_count,
    CAST(COALESCE((SELECT MAX(se.seq) FROM stream_events se WHERE se.session_id = s.id), 0) AS INTEGER) AS archive_revision,
    CAST(
        CASE WHEN EXISTS (
            SELECT 1 FROM dialogs d WHERE d.session_id = s.id AND d.state IN ('pending', 'answering')
        ) THEN 1 ELSE 0 END
    AS INTEGER) AS has_live_dialog,
    CAST(
        CASE WHEN EXISTS (
            SELECT 1 FROM delivery_attempts da WHERE da.session_id = s.id AND da.state = 'dispatching'
        ) OR EXISTS (
            SELECT 1 FROM queued_messages qm WHERE qm.session_id = s.id AND qm.state = 'dispatching'
        ) THEN 1 ELSE 0 END
    AS INTEGER) AS has_dispatching,
    CAST(
        CASE WHEN EXISTS (
            SELECT 1 FROM queued_messages qm WHERE qm.session_id = s.id AND qm.state = 'queued'
        ) THEN 1 ELSE 0 END
    AS INTEGER) AS has_queued_message,
    CAST(
        CASE WHEN EXISTS (
            SELECT 1 FROM queued_messages qm WHERE qm.session_id = s.id AND qm.state IN ('paused', 'blocked', 'oversized', 'uncertain')
        ) THEN 1 ELSE 0 END
    AS INTEGER) AS has_non_runnable_queue,
    CAST((SELECT COUNT(*) FROM session_projects sp WHERE sp.session_id = s.id) AS INTEGER) AS project_count,
    CAST(COALESCE((SELECT sp.name FROM session_projects sp WHERE sp.session_id = s.id ORDER BY sp.added_at ASC, sp.name ASC LIMIT 1), '') AS TEXT) AS first_project_name,
    CAST(COALESCE(rp.result_turn_id, '') AS TEXT) AS result_turn_id,
    CAST(COALESCE(rp.result_status, '') AS TEXT) AS result_status,
    CAST(COALESCE(rp.result_text, '') AS TEXT) AS result_text,
    CAST((SELECT COUNT(*) FROM streams st WHERE st.session_id = s.id AND st.role = 'subagent' AND st.status = 'running') AS INTEGER) AS running_subagents
FROM sessions s
LEFT JOIN session_result_projections rp ON rp.session_id = s.id
LEFT JOIN session_snoozes sn ON sn.session_id = s.id
WHERE s.deleted_at IS NULL;

DROP INDEX IF EXISTS idx_streams_running_external;
DROP INDEX IF EXISTS idx_sessions_kind_parent;

ALTER TABLE queued_messages DROP COLUMN origin;
ALTER TABLE streams DROP COLUMN wake_delivered_turn_id;
ALTER TABLE streams DROP COLUMN has_pending_dialog;
ALTER TABLE streams DROP COLUMN target_session_id;
ALTER TABLE streams DROP COLUMN target_node_id;
ALTER TABLE sessions DROP COLUMN subagent_depth;
ALTER TABLE sessions DROP COLUMN parent_session_id;
ALTER TABLE sessions DROP COLUMN parent_node_id;
ALTER TABLE sessions DROP COLUMN kind;
-- +goose StatementEnd
