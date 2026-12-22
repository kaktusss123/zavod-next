-- name: InsertSession :exec
INSERT INTO sessions (
    id, title, title_manual, harness, native_session_id, workspace_dir,
    model_id, thinking_level, service_tier, permission_mode, status,
    kind, parent_node_id, parent_session_id, subagent_depth,
    queue_paused, active_launch_id, sandbox_restart_required,
    archived_at, deleted_at, created_at, updated_at, status_changed_at
) VALUES (
    ?, ?, ?, ?, ?, ?,
    ?, ?, ?, ?, ?,
    ?, ?, ?, ?,
    ?, ?, ?,
    ?, ?, ?, ?, ?
);

-- name: GetSessionByID :one
SELECT
    s.id,
    s.title,
    s.title_manual,
    s.harness,
    s.native_session_id,
    s.pending_handoff_path,
    s.workspace_dir,
    s.model_id,
    s.thinking_level,
    s.service_tier,
    s.permission_mode,
    s.status,
    s.kind,
    s.parent_node_id,
    s.parent_session_id,
    s.subagent_depth,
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
SELECT * FROM shell_session_summaries
WHERE kind <> 'subagent'
ORDER BY updated_at DESC, id ASC;

-- name: ListAllShellSessions :many
SELECT * FROM shell_session_summaries
ORDER BY updated_at DESC, id ASC;

-- name: ListShellUpserts :many
SELECT * FROM shell_session_summaries
WHERE id IN (sqlc.arg(target), sqlc.arg(owner))
ORDER BY id = ?1 DESC;

-- name: GetShellSession :one
SELECT * FROM shell_session_summaries
WHERE id = ?;

-- name: UpdateSessionMeta :execrows
UPDATE sessions
SET
    title = ?,
    title_manual = ?,
    model_id = ?,
    thinking_level = ?,
    service_tier = ?,
    permission_mode = ?,
    archived_at = ?,
    updated_at = ?
WHERE id = ? AND deleted_at IS NULL;

-- name: UpdateSessionRuntime :execrows
UPDATE sessions
SET
    status = sqlc.arg(status),
    status_changed_at = CASE
        WHEN status != sqlc.arg(status) OR status_changed_at = '' THEN sqlc.arg(updated_at)
        ELSE status_changed_at
    END,
    native_session_id = sqlc.arg(native_session_id),
    updated_at = sqlc.arg(updated_at)
WHERE id = sqlc.arg(id) AND deleted_at IS NULL;

-- name: TouchSessionUpdatedAt :exec
UPDATE sessions
SET updated_at = ?
WHERE id = ?;

-- name: ClearSessionArchivedAt :execrows
UPDATE sessions
SET archived_at = NULL, updated_at = ?
WHERE id = ? AND deleted_at IS NULL AND archived_at IS NOT NULL;

-- name: GetSessionSnooze :one
SELECT snoozed_until, snooze_indefinite, woken
FROM session_snoozes
WHERE session_id = ?;

-- name: UpsertSessionSnooze :exec
INSERT INTO session_snoozes (session_id, snoozed_until, snooze_indefinite, updated_at)
VALUES (?, ?, ?, ?)
ON CONFLICT(session_id) DO UPDATE SET
    snoozed_until = excluded.snoozed_until,
    snooze_indefinite = excluded.snooze_indefinite,
    woken = 0,
    updated_at = excluded.updated_at;

-- name: ClearSessionSnooze :execrows
DELETE FROM session_snoozes
WHERE session_id = ?;

-- name: ClearActiveSessionSnooze :execrows
DELETE FROM session_snoozes
WHERE session_id = ? AND woken = 0
  AND (snooze_indefinite = 1 OR snoozed_until > strftime('%Y-%m-%dT%H:%M:%fZ', sqlc.arg(now)));

-- name: MarkSessionSnoozeWoken :exec
UPDATE session_snoozes SET woken = 1, updated_at = ? WHERE session_id = ?;

-- name: ListExpiredSnoozeSessionIDs :many
SELECT sn.session_id
FROM session_snoozes sn
JOIN sessions s ON s.id = sn.session_id
WHERE s.deleted_at IS NULL
  AND sn.snoozed_until IS NOT NULL
  AND sn.snooze_indefinite = 0
  AND sn.woken = 0
  AND sn.snoozed_until <= ?
ORDER BY sn.snoozed_until ASC, sn.session_id ASC;

-- name: GetNextSnoozeExpiry :one
SELECT sn.snoozed_until
FROM session_snoozes sn
JOIN sessions s ON s.id = sn.session_id
WHERE s.deleted_at IS NULL
  AND sn.snoozed_until IS NOT NULL
  AND sn.snooze_indefinite = 0
  AND sn.woken = 0
ORDER BY sn.snoozed_until ASC
LIMIT 1;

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

-- name: RevokeSessionLaunch :execrows
UPDATE sessions
SET
    active_launch_id = active_launch_id + 1,
    intake_fence = intake_fence + 1,
    queue_paused = CASE WHEN sqlc.arg(pause_queue) THEN 1 ELSE queue_paused END,
    status = CASE
        WHEN status IN ('running', 'stopping', 'waiting_input')
          OR EXISTS (SELECT 1 FROM runtime_leases rl WHERE rl.session_id = sessions.id)
        THEN 'stopping'
        ELSE status
    END,
    status_changed_at = CASE
        WHEN status != 'stopping'
          AND (
              status IN ('running', 'stopping', 'waiting_input')
              OR EXISTS (SELECT 1 FROM runtime_leases rl WHERE rl.session_id = sessions.id)
          )
        THEN sqlc.arg(updated_at)
        ELSE status_changed_at
    END,
    updated_at = sqlc.arg(updated_at)
WHERE id = sqlc.arg(id) AND deleted_at IS NULL;

-- name: SetSessionQueuePaused :execrows
UPDATE sessions
SET queue_paused = ?, updated_at = ?
WHERE id = ? AND deleted_at IS NULL;

-- name: GetSessionQueuePaused :one
SELECT queue_paused
FROM sessions
WHERE id = ? AND deleted_at IS NULL;

-- name: GetSessionInputSettings :one
SELECT
    harness,
    model_id,
    thinking_level,
    service_tier,
    permission_mode,
    queue_paused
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
SELECT session_id, launch_attempt_id, pid, pgid, process_identity, started_at, safe_through_seq
FROM runtime_leases
ORDER BY started_at ASC, session_id ASC;

-- name: MarkActiveSessionsInterrupted :many
UPDATE sessions
SET status = 'interrupted', status_changed_at = sqlc.arg(updated_at), updated_at = sqlc.arg(updated_at)
WHERE status IN ('running', 'stopping', 'waiting_input', '') AND deleted_at IS NULL
RETURNING id;

-- name: RecordOpenedNativeSession :exec
INSERT INTO native_session_origins (session_id, native_session_id)
VALUES (?, ?)
ON CONFLICT(session_id) DO UPDATE SET native_session_id = excluded.native_session_id;

-- name: PreserveDeletedCreateCommands :exec
INSERT INTO deleted_create_commands (command_id, body_hash)
SELECT command_id, body_hash
FROM command_receipts
WHERE session_id = ? AND operation = 'create_session' AND target_id = '';

-- name: GetDeletedCreateCommandHash :one
SELECT body_hash FROM deleted_create_commands WHERE command_id = ?;

-- name: InitSessionResultProjection :exec
INSERT OR IGNORE INTO session_result_projections (session_id)
VALUES (?);

-- name: GetSessionResultProjection :one
SELECT
    session_id,
    last_processed_seq,
    active_turn_id,
    active_turn_first_seq,
    active_turn_closed,
    draft_text,
    draft_streaming,
    draft_truncated,
    result_turn_id,
    result_status,
    result_text
FROM session_result_projections
WHERE session_id = ?;

-- name: UpsertSessionResultProjection :exec
INSERT INTO session_result_projections (
    session_id,
    last_processed_seq,
    active_turn_id,
    active_turn_first_seq,
    active_turn_closed,
    draft_text,
    draft_streaming,
    draft_truncated,
    result_turn_id,
    result_status,
    result_text
) VALUES (
    ?, ?, ?, ?, ?,
    ?, ?, ?, ?, ?,
    ?
)
ON CONFLICT(session_id) DO UPDATE SET
    last_processed_seq = excluded.last_processed_seq,
    active_turn_id = excluded.active_turn_id,
    active_turn_first_seq = excluded.active_turn_first_seq,
    active_turn_closed = excluded.active_turn_closed,
    draft_text = excluded.draft_text,
    draft_streaming = excluded.draft_streaming,
    draft_truncated = excluded.draft_truncated,
    result_turn_id = excluded.result_turn_id,
    result_status = excluded.result_status,
    result_text = excluded.result_text;

-- name: HasEarlierRootTurnEvent :one
SELECT CAST(
    CASE WHEN EXISTS (
        SELECT 1
        FROM stream_events
        WHERE stream_id = ?
          AND turn_id = ?
          AND seq < ?
    ) THEN 1 ELSE 0 END
AS INTEGER) AS has_earlier;

-- name: ListRootResultEventsPage :many
SELECT
    seq,
    turn_id,
    kind,
    CAST(
        CASE WHEN kind IN ('message', 'turn') THEN payload_json ELSE '' END
    AS TEXT) AS payload_json
FROM stream_events
WHERE session_id = ?
  AND stream_id = ?
  AND seq > ?
  AND kind IN ('message', 'thinking', 'tool_call', 'turn')
ORDER BY seq ASC
LIMIT ?;

-- name: ListSessionsNeedingResultProjectionSync :many
SELECT s.id
FROM sessions s
LEFT JOIN session_result_projections rp ON rp.session_id = s.id
WHERE s.deleted_at IS NULL
  AND (
      rp.session_id IS NULL
      OR EXISTS (
          SELECT 1
          FROM stream_events se
          WHERE se.stream_id = s.id || ':root'
            AND se.seq > rp.last_processed_seq
            AND se.kind IN ('message', 'thinking', 'tool_call', 'turn')
      )
  )
ORDER BY s.created_at ASC, s.id ASC;
