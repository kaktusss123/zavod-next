-- name: InsertSession :exec
INSERT INTO sessions (
    id, title, harness, native_session_id, workspace_dir,
    model_id, thinking_level, permission_mode, status,
    queue_paused, active_launch_id, sandbox_restart_required,
    archived_at, deleted_at, created_at, updated_at
) VALUES (
    ?, ?, ?, ?, ?,
    ?, ?, ?, ?,
    ?, ?, ?,
    ?, ?, ?, ?
);

-- name: GetSessionByID :one
SELECT
    s.id,
    s.title,
    s.harness,
    s.native_session_id,
    s.workspace_dir,
    s.model_id,
    s.thinking_level,
    s.permission_mode,
    s.status,
    s.queue_paused,
    s.active_launch_id,
    s.sandbox_restart_required,
    s.archived_at,
    s.deleted_at,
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
    AS INTEGER) AS has_uncertain
FROM sessions s
WHERE s.id = ? AND s.deleted_at IS NULL;

-- name: ListShellSessions :many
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
WHERE s.deleted_at IS NULL
ORDER BY s.updated_at DESC, s.id ASC;

-- name: UpdateSessionMeta :execrows
UPDATE sessions
SET
    title = ?,
    model_id = ?,
    thinking_level = ?,
    permission_mode = ?,
    archived_at = ?,
    updated_at = ?
WHERE id = ? AND deleted_at IS NULL;

-- name: UpdateSessionRuntime :execrows
UPDATE sessions
SET
    status = ?,
    native_session_id = ?,
    updated_at = ?
WHERE id = ? AND deleted_at IS NULL;

-- name: TouchSessionUpdatedAt :exec
UPDATE sessions
SET updated_at = ?
WHERE id = ?;

-- name: SetSessionSandboxRestartRequired :exec
UPDATE sessions
SET sandbox_restart_required = ?, updated_at = ?
WHERE id = ?;

-- name: DeleteSessionByID :execrows
DELETE FROM sessions
WHERE id = ?;

-- name: ReserveSessionLaunch :one
UPDATE sessions
SET active_launch_id = active_launch_id + 1, updated_at = ?
WHERE id = ? AND deleted_at IS NULL
RETURNING active_launch_id;

-- name: GetSessionActiveLaunch :one
SELECT active_launch_id
FROM sessions
WHERE id = ? AND deleted_at IS NULL;

-- name: RevokeSessionLaunchAndPause :execrows
UPDATE sessions
SET
    active_launch_id = active_launch_id + 1,
    queue_paused = 1,
    status = CASE
        WHEN status IN ('running', 'stopping', 'waiting_input')
          OR EXISTS (SELECT 1 FROM runtime_leases rl WHERE rl.session_id = sessions.id)
        THEN 'stopping'
        ELSE status
    END,
    updated_at = ?
WHERE id = ? AND deleted_at IS NULL;

-- name: SetSessionQueuePaused :execrows
UPDATE sessions
SET queue_paused = ?, updated_at = ?
WHERE id = ? AND deleted_at IS NULL;

-- name: GetSessionQueuePaused :one
SELECT queue_paused
FROM sessions
WHERE id = ? AND deleted_at IS NULL;

-- name: GetRuntimeLeaseLaunchBySession :one
SELECT launch_attempt_id
FROM runtime_leases
WHERE session_id = ?;

-- name: UpsertRuntimeLease :exec
INSERT INTO runtime_leases (session_id, launch_attempt_id, pid, pgid, process_identity, started_at)
VALUES (?, ?, ?, ?, ?, ?)
ON CONFLICT(session_id) DO UPDATE SET
    launch_attempt_id = excluded.launch_attempt_id,
    pid = excluded.pid,
    pgid = excluded.pgid,
    process_identity = excluded.process_identity,
    started_at = excluded.started_at;

-- name: DeleteRuntimeLeaseByLaunch :execrows
DELETE FROM runtime_leases
WHERE session_id = ? AND launch_attempt_id = ?;

-- name: DeleteRuntimeLeaseBySession :execrows
DELETE FROM runtime_leases
WHERE session_id = ?;

-- name: HasRuntimeLease :one
SELECT CAST(
    CASE WHEN EXISTS (SELECT 1 FROM runtime_leases WHERE session_id = ?) THEN 1 ELSE 0 END
AS INTEGER) AS has_lease;

-- name: ListRuntimeLeases :many
SELECT session_id, launch_attempt_id, pid, pgid, process_identity, started_at
FROM runtime_leases
ORDER BY started_at ASC, session_id ASC;

-- name: MarkActiveSessionsInterrupted :many
UPDATE sessions
SET status = 'interrupted', updated_at = ?
WHERE status IN ('running', 'stopping', 'waiting_input') AND deleted_at IS NULL
RETURNING id;

-- name: RecordOpenedNativeSession :exec
INSERT INTO native_session_origins (session_id, native_session_id)
VALUES (?, ?)
ON CONFLICT(session_id) DO UPDATE SET native_session_id = excluded.native_session_id;
