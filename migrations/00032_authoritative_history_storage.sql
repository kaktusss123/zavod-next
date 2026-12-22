-- +goose Up
-- +goose StatementBegin
ALTER TABLE sessions
    ADD COLUMN compacted_through_seq INTEGER NOT NULL DEFAULT 0;

CREATE TABLE session_tool_body_chunks (
    session_id     TEXT    NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
    block_seq      INTEGER NOT NULL,
    from_seq       INTEGER NOT NULL,
    format_version INTEGER NOT NULL,
    tier           INTEGER NOT NULL DEFAULT 0,
    key_hashes     BLOB    NOT NULL,
    payload_zstd   BLOB    NOT NULL,
    PRIMARY KEY (session_id, block_seq)
);

CREATE TABLE session_secret_marks (
    session_id             TEXT    NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
    stream_id              TEXT    NOT NULL,
    turn_id                TEXT    NOT NULL,
    tool_call_id           TEXT    NOT NULL,
    invalidate_through_seq INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (session_id, stream_id, turn_id, tool_call_id)
);

CREATE TABLE session_secret_child_streams (
    session_id      TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
    child_stream_id TEXT NOT NULL,
    PRIMARY KEY (session_id, child_stream_id)
);

INSERT OR IGNORE INTO session_secret_marks (
    session_id, stream_id, turn_id, tool_call_id, invalidate_through_seq
)
SELECT
    se.session_id,
    se.stream_id,
    se.turn_id,
    se.secret_tool_call_id,
    CAST(CASE WHEN MIN(se.seq) > 0 THEN MIN(se.seq) - 1 ELSE 0 END AS INTEGER)
FROM stream_events se
WHERE se.secret_tool_call_id <> ''
GROUP BY se.session_id, se.stream_id, se.turn_id, se.secret_tool_call_id;

INSERT OR IGNORE INTO session_secret_child_streams (session_id, child_stream_id)
SELECT DISTINCT
    sm.session_id,
    CAST(json_extract(te.payload_json, '$.childStreamId') AS TEXT)
FROM session_secret_marks sm
JOIN stream_events te
  ON te.session_id = sm.session_id
 AND te.stream_id = sm.stream_id
 AND te.turn_id = sm.turn_id
 AND te.kind = 'tool_call'
WHERE json_valid(te.payload_json)
  AND json_extract(te.payload_json, '$.toolCallId') = sm.tool_call_id
  AND COALESCE(json_extract(te.payload_json, '$.childStreamId'), '') <> '';
-- +goose StatementEnd

-- +goose StatementBegin
DROP TRIGGER IF EXISTS trg_stream_events_fts_delete;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_stream_events_fts_delete
AFTER DELETE ON stream_events
WHEN EXISTS (
    SELECT 1
    FROM sessions
    WHERE id = OLD.session_id
      AND deleted_at IS NULL
      AND OLD.seq > compacted_through_seq
)
BEGIN
    DELETE FROM session_search_fts WHERE session_id = OLD.session_id AND seq = OLD.seq;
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
    s.kind,
    s.parent_session_id,
    s.queue_paused,
    s.archived_at,
    sn.snoozed_until,
    CAST(COALESCE(sn.woken, 0) AS INTEGER) AS snooze_woken,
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
    CAST(
        (SELECT COUNT(*) FROM dialogs d WHERE d.session_id = s.id AND d.state = 'pending') +
        (SELECT COUNT(*) FROM streams st WHERE st.session_id = s.id AND st.role = 'subagent' AND st.status = 'running' AND st.has_pending_dialog != 0)
    AS INTEGER) AS pending_dialogs_count,
    CAST((SELECT COUNT(*) FROM queued_messages qm WHERE qm.session_id = s.id) AS INTEGER) AS queued_count,
    CAST(MAX(s.compacted_through_seq, COALESCE((SELECT MAX(se.seq) FROM stream_events se WHERE se.session_id = s.id), 0)) AS INTEGER) AS archive_revision,
    CAST(
        CASE WHEN EXISTS (
            SELECT 1 FROM dialogs d WHERE d.session_id = s.id AND d.state IN ('pending', 'answering')
        ) OR EXISTS (
            SELECT 1 FROM streams st WHERE st.session_id = s.id AND st.role = 'subagent' AND st.status = 'running' AND st.has_pending_dialog != 0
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

-- +goose Down
-- +goose StatementBegin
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
    CAST(COALESCE(sn.woken, 0) AS INTEGER) AS snooze_woken,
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
    CAST(
        (SELECT COUNT(*) FROM dialogs d WHERE d.session_id = s.id AND d.state = 'pending') +
        (SELECT COUNT(*) FROM streams st WHERE st.session_id = s.id AND st.role = 'subagent' AND st.status = 'running' AND st.has_pending_dialog != 0)
    AS INTEGER) AS pending_dialogs_count,
    CAST((SELECT COUNT(*) FROM queued_messages qm WHERE qm.session_id = s.id) AS INTEGER) AS queued_count,
    CAST(COALESCE((SELECT MAX(se.seq) FROM stream_events se WHERE se.session_id = s.id), 0) AS INTEGER) AS archive_revision,
    CAST(
        CASE WHEN EXISTS (
            SELECT 1 FROM dialogs d WHERE d.session_id = s.id AND d.state IN ('pending', 'answering')
        ) OR EXISTS (
            SELECT 1 FROM streams st WHERE st.session_id = s.id AND st.role = 'subagent' AND st.status = 'running' AND st.has_pending_dialog != 0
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
DROP TABLE IF EXISTS session_secret_child_streams;
DROP TABLE IF EXISTS session_secret_marks;
DROP TABLE IF EXISTS session_tool_body_chunks;
ALTER TABLE sessions DROP COLUMN compacted_through_seq;
-- +goose StatementEnd
