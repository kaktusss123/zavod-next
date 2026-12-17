-- name: GetSessionHarnessThread :one
SELECT session_id, harness, native_session_id, last_seen_seq, updated_at
FROM session_harness_threads
WHERE session_id = ? AND harness = ?;

-- name: HasSessionNativeThread :one
SELECT CAST(
    CASE WHEN EXISTS (
        SELECT 1
        FROM session_harness_threads
        WHERE session_id = ?
          AND harness = ?
          AND native_session_id = ?
          AND native_session_id <> ''
    ) THEN 1 ELSE 0 END
AS INTEGER) AS has_thread;

-- name: UpsertSessionHarnessThread :exec
INSERT INTO session_harness_threads (
    session_id, harness, native_session_id, last_seen_seq, updated_at
) VALUES (
    ?, ?, ?, ?, ?
)
ON CONFLICT(session_id, harness) DO UPDATE SET
    native_session_id = excluded.native_session_id,
    last_seen_seq = excluded.last_seen_seq,
    updated_at = excluded.updated_at;

-- name: SyncOpenedSessionHarnessThread :exec
INSERT INTO session_harness_threads (
    session_id, harness, native_session_id, last_seen_seq, updated_at
) VALUES (
    ?, ?, ?, 0, ?
)
ON CONFLICT(session_id, harness) DO UPDATE SET
    last_seen_seq = CASE
        WHEN session_harness_threads.native_session_id = excluded.native_session_id
        THEN session_harness_threads.last_seen_seq
        ELSE 0
    END,
    native_session_id = excluded.native_session_id,
    updated_at = excluded.updated_at;

-- name: AdvanceSessionHarnessThreadSeq :exec
INSERT INTO session_harness_threads (
    session_id, harness, native_session_id, last_seen_seq, updated_at
) VALUES (
    ?, ?, ?, ?, ?
)
ON CONFLICT(session_id, harness) DO UPDATE SET
    last_seen_seq = CASE
        WHEN session_harness_threads.native_session_id = excluded.native_session_id
             AND session_harness_threads.last_seen_seq > excluded.last_seen_seq
        THEN session_harness_threads.last_seen_seq
        ELSE excluded.last_seen_seq
    END,
    native_session_id = excluded.native_session_id,
    updated_at = excluded.updated_at;

-- name: DeleteSessionHarnessThread :exec
DELETE FROM session_harness_threads
WHERE session_id = ? AND harness = ?;

-- name: DeleteNativeSessionOrigin :exec
DELETE FROM native_session_origins
WHERE session_id = ?;

-- name: UpdateSessionHandoff :execrows
UPDATE sessions
SET
    harness = sqlc.arg(harness),
    model_id = sqlc.arg(model_id),
    thinking_level = sqlc.arg(thinking_level),
    service_tier = sqlc.arg(service_tier),
    permission_mode = sqlc.arg(permission_mode),
    native_session_id = sqlc.arg(native_session_id),
    pending_handoff_path = sqlc.arg(pending_handoff_path),
    status = sqlc.arg(status),
    status_changed_at = CASE
        WHEN status != sqlc.arg(status) OR status_changed_at = '' THEN sqlc.arg(updated_at)
        ELSE status_changed_at
    END,
    sandbox_restart_required = 0,
    updated_at = sqlc.arg(updated_at)
WHERE id = sqlc.arg(id) AND deleted_at IS NULL;

-- name: UpdateRootStreamHarness :exec
UPDATE streams
SET harness = ?, model_id = ?
WHERE id = ? AND session_id = ? AND role = 'root';

-- name: ClearSessionPendingHandoff :execrows
UPDATE sessions
SET pending_handoff_path = ''
WHERE id = ? AND pending_handoff_path = ? AND deleted_at IS NULL;

-- name: ResetSessionStaleNativeThread :execrows
UPDATE sessions
SET
    native_session_id = '',
    pending_handoff_path = ?,
    updated_at = ?
WHERE id = ? AND deleted_at IS NULL;

-- name: GetMaxSessionEventSeq :one
SELECT CAST(COALESCE(MAX(seq), 0) AS INTEGER) AS max_seq
FROM stream_events
WHERE session_id = ?;

-- name: HasQueuedMessages :one
SELECT CAST(
    CASE WHEN EXISTS (
        SELECT 1 FROM queued_messages WHERE session_id = ?
    ) THEN 1 ELSE 0 END
AS INTEGER) AS has_queued;

-- name: ListRootStreamEventsAfter :many
SELECT seq, session_id, stream_id, turn_id, kind, payload_json, created_at,
       secret_tool_call_id, secret_uncertain_after_seq
FROM stream_events
WHERE session_id = ?
  AND stream_id = ?
  AND seq > ?
ORDER BY seq ASC;

-- name: ListRootPlanEventsDesc :many
SELECT seq, payload_json
FROM stream_events
WHERE session_id = ?
  AND stream_id = ?
  AND kind = 'plan'
ORDER BY seq DESC
LIMIT 10;
