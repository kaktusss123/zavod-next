-- +goose Up
-- +goose StatementBegin

CREATE INDEX idx_streams_session_role_status ON streams(session_id, role, status);

DROP VIEW shell_session_summaries;

CREATE VIEW shell_session_summaries AS
SELECT
    s.id,
    s.title,
    s.harness,
    s.status,
    s.queue_paused,
    s.archived_at,
    s.created_at,
    s.updated_at,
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
    s.queue_paused,
    s.archived_at,
    s.created_at,
    s.updated_at,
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
    CAST(COALESCE(rp.result_text, '') AS TEXT) AS result_text
FROM sessions s
LEFT JOIN session_result_projections rp ON rp.session_id = s.id
WHERE s.deleted_at IS NULL;

DROP INDEX idx_streams_session_role_status;

-- +goose StatementEnd
