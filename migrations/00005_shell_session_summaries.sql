-- +goose Up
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
    CAST((SELECT COUNT(*) FROM queued_messages qm WHERE qm.session_id = s.id) AS INTEGER) AS queued_count
FROM sessions s
WHERE s.deleted_at IS NULL;

-- +goose Down
DROP VIEW shell_session_summaries;
