-- name: UpsertStream :one
INSERT INTO streams (
    id, session_id, parent_stream_id, parent_tool_call_id, role,
    title, harness, model_id, status, started_at, finished_at,
    target_node_id, target_session_id, has_pending_dialog, wake_delivered_turn_id,
    thinking_level, active_activity_json
) VALUES (
    ?, ?, ?, ?, ?,
    ?, ?, ?, ?, ?, ?,
    ?, ?, ?, ?,
    ?, ?
)
ON CONFLICT(id) DO UPDATE SET
    parent_stream_id = excluded.parent_stream_id,
    parent_tool_call_id = CASE
        WHEN excluded.parent_tool_call_id = '' THEN streams.parent_tool_call_id
        WHEN excluded.parent_tool_call_id = streams.id
            AND streams.parent_tool_call_id <> ''
            AND streams.parent_tool_call_id <> streams.id THEN streams.parent_tool_call_id
        ELSE excluded.parent_tool_call_id
    END,
    role = excluded.role,
    title = excluded.title,
    harness = excluded.harness,
    model_id = excluded.model_id,
    thinking_level = excluded.thinking_level,
    status = excluded.status,
    finished_at = excluded.finished_at,
    target_node_id = excluded.target_node_id,
    target_session_id = excluded.target_session_id,
    has_pending_dialog = excluded.has_pending_dialog,
    wake_delivered_turn_id = excluded.wake_delivered_turn_id,
    active_activity_json = excluded.active_activity_json
WHERE streams.session_id = excluded.session_id
  AND (streams.parent_stream_id IS NOT excluded.parent_stream_id
    OR streams.parent_tool_call_id IS NOT (CASE
        WHEN excluded.parent_tool_call_id = '' THEN streams.parent_tool_call_id
        WHEN excluded.parent_tool_call_id = streams.id
            AND streams.parent_tool_call_id <> ''
            AND streams.parent_tool_call_id <> streams.id THEN streams.parent_tool_call_id
        ELSE excluded.parent_tool_call_id
    END)
    OR streams.role IS NOT excluded.role
    OR streams.title IS NOT excluded.title
    OR streams.harness IS NOT excluded.harness
    OR streams.model_id IS NOT excluded.model_id
    OR streams.thinking_level IS NOT excluded.thinking_level
    OR streams.status IS NOT excluded.status
    OR streams.finished_at IS NOT excluded.finished_at
    OR streams.target_node_id IS NOT excluded.target_node_id
    OR streams.target_session_id IS NOT excluded.target_session_id
    OR streams.has_pending_dialog IS NOT excluded.has_pending_dialog
    OR streams.wake_delivered_turn_id IS NOT excluded.wake_delivered_turn_id
    OR streams.active_activity_json IS NOT excluded.active_activity_json)
RETURNING *;

-- name: ListStreamsBySession :many
SELECT id, session_id, parent_stream_id, parent_tool_call_id, role,
       title, harness, model_id, status, started_at, finished_at,
       target_node_id, target_session_id, has_pending_dialog, wake_delivered_turn_id,
       thinking_level, active_activity_json
FROM streams
WHERE session_id = ?
ORDER BY started_at ASC, id ASC;

-- name: GetSessionStream :one
SELECT id, session_id, parent_stream_id, parent_tool_call_id, role,
       title, harness, model_id, status, started_at, finished_at,
       target_node_id, target_session_id, has_pending_dialog, wake_delivered_turn_id,
       thinking_level, active_activity_json
FROM streams
WHERE session_id = ? AND id = ?;

-- name: ListRunningExternalSubagentStreams :many
SELECT id, session_id, parent_stream_id, parent_tool_call_id, role,
       title, harness, model_id, status, started_at, finished_at,
       target_node_id, target_session_id, has_pending_dialog, wake_delivered_turn_id,
       thinking_level, active_activity_json
FROM streams
WHERE role = 'subagent' AND status = 'running' AND target_session_id <> ''
ORDER BY started_at ASC, id ASC;

-- name: ListExternalStreamsByParentTarget :many
SELECT id, session_id, parent_stream_id, parent_tool_call_id, role,
       title, harness, model_id, status, started_at, finished_at,
       target_node_id, target_session_id, has_pending_dialog, wake_delivered_turn_id,
       thinking_level, active_activity_json
FROM streams
WHERE session_id = ? AND role = 'subagent' AND target_node_id = ? AND target_session_id = ?
ORDER BY started_at ASC, id ASC;

-- name: UpdateStreamWakeDelivered :execrows
UPDATE streams
SET wake_delivered_turn_id = ?
WHERE session_id = ? AND id = ?;

-- name: GetSubagentStreamStatus :one
SELECT status
FROM streams
WHERE session_id = ? AND id = ? AND role = 'subagent';

-- name: UpdateSubagentStreamStatus :one
UPDATE streams
SET status = ?1, finished_at = ?2,
    active_activity_json = CASE WHEN ?1 = 'running' THEN active_activity_json ELSE '' END
WHERE session_id = ?3 AND id = ?4 AND role = 'subagent'
RETURNING *;

-- name: InterruptSubagentStream :one
UPDATE streams
SET status = 'interrupted', finished_at = ?, has_pending_dialog = 0, active_activity_json = ''
WHERE session_id = ? AND id = ? AND role = 'subagent' AND status = 'running' AND target_session_id = ''
RETURNING *;

-- name: InterruptRunningSubagents :many
UPDATE streams
SET status = 'interrupted', finished_at = ?, has_pending_dialog = 0, active_activity_json = ''
WHERE role = 'subagent'
  AND status = 'running'
  AND (target_node_id = '' OR target_node_id = (SELECT node_id FROM node_meta LIMIT 1))
RETURNING *;

-- name: InsertStreamEvent :exec
INSERT INTO stream_events (
    seq, session_id, stream_id, turn_id, kind, payload_json, created_at
) VALUES (
    ?, ?, ?, ?, ?, ?, ?
);

-- name: InsertSecretStreamEvent :exec
INSERT INTO stream_events (
    seq, session_id, stream_id, turn_id, kind, payload_json, created_at,
    secret_tool_call_id
) VALUES (
    ?, ?, ?, ?, ?, ?, ?, ?
);

-- name: DeleteUnsealedSessionHistoryChunks :exec
DELETE FROM session_history_chunks
WHERE session_id = ?1
  AND chunk_seq > COALESCE((SELECT compacted_through_seq FROM sessions WHERE id = ?1), 0);

-- name: ListSealedHistoryChunkPayloadsUpTo :many
SELECT c.format_version, c.payload_flate
FROM session_history_chunks c
JOIN sessions s ON s.id = c.session_id
WHERE c.session_id = ?1
  AND s.compacted_through_seq > 0
  AND c.chunk_seq <= s.compacted_through_seq
  AND c.from_seq < ?2
ORDER BY c.chunk_seq ASC;

-- name: UpsertSessionSecretMark :exec
INSERT INTO session_secret_marks (
    session_id, stream_id, turn_id, tool_call_id, invalidate_through_seq
) VALUES (
    ?, ?, ?, ?, ?
)
ON CONFLICT(session_id, stream_id, turn_id, tool_call_id) DO UPDATE SET
    invalidate_through_seq = MIN(session_secret_marks.invalidate_through_seq, excluded.invalidate_through_seq);

-- name: InsertSessionSecretChildStream :exec
INSERT OR IGNORE INTO session_secret_child_streams (session_id, child_stream_id)
VALUES (?, ?);

-- name: ListSecretChildStreamsBySession :many
SELECT child_stream_id
FROM session_secret_child_streams
WHERE session_id = ?;

-- name: ListSecretMarksBySession :many
WITH combined AS (
    SELECT sm.stream_id AS stream_id,
           sm.turn_id AS turn_id,
           sm.tool_call_id AS tool_call_id,
           sm.invalidate_through_seq AS invalidate_through_seq
    FROM session_secret_marks sm
    WHERE sm.session_id = sqlc.arg(session_id)
    UNION ALL
    SELECT se.stream_id AS stream_id,
           se.turn_id AS turn_id,
           se.secret_tool_call_id AS tool_call_id,
           CAST(CASE WHEN se.seq > 0 THEN se.seq - 1 ELSE 0 END AS INTEGER) AS invalidate_through_seq
    FROM stream_events se
    WHERE se.session_id = sqlc.arg(session_id)
      AND se.secret_tool_call_id <> ''
)
SELECT stream_id,
       turn_id,
       tool_call_id,
       CAST(MIN(invalidate_through_seq) AS INTEGER) AS invalidate_through_seq
FROM combined
GROUP BY stream_id, turn_id, tool_call_id;

-- name: HasSecretToolCall :one
SELECT CAST(
    CASE WHEN EXISTS (
        SELECT 1
        FROM session_secret_marks sm
        WHERE sm.session_id = sqlc.arg(session_id)
          AND sm.stream_id = sqlc.arg(stream_id)
          AND sm.turn_id = sqlc.arg(turn_id)
          AND sm.tool_call_id = sqlc.arg(tool_call_id)
    ) OR EXISTS (
        SELECT 1
        FROM stream_events se
        WHERE se.session_id = sqlc.arg(session_id)
          AND se.secret_tool_call_id <> ''
          AND se.secret_tool_call_id = sqlc.arg(tool_call_id)
          AND se.stream_id = sqlc.arg(stream_id)
          AND se.turn_id = sqlc.arg(turn_id)
    ) THEN 1 ELSE 0 END
AS INTEGER) AS is_secret;

-- name: HasSubagentStreams :one
SELECT CAST(
    CASE WHEN EXISTS (
        SELECT 1
        FROM streams
        WHERE session_id = ?
          AND role = 'subagent'
    ) THEN 1 ELSE 0 END
AS INTEGER) AS has_subagents;

-- name: ListChildStreamsByToolCallAddress :many
SELECT DISTINCT CAST(json_extract(se.payload_json, '$.childStreamId') AS TEXT) AS child_stream_id
FROM stream_events se
WHERE se.stream_id = sqlc.arg(stream_id)
  AND se.session_id = sqlc.arg(session_id)
  AND se.turn_id = sqlc.arg(turn_id)
  AND se.kind = 'tool_call'
  AND CASE WHEN json_valid(se.payload_json) THEN
      json_extract(se.payload_json, '$.toolCallId') = sqlc.arg(tool_call_id)
      AND COALESCE(json_extract(se.payload_json, '$.childStreamId'), '') <> ''
  ELSE 0 END;

-- name: ListStreamEventsBySession :many
SELECT seq, session_id, stream_id, turn_id, kind, payload_json, created_at,
       secret_tool_call_id, secret_uncertain_after_seq
FROM stream_events
WHERE session_id = ?
ORDER BY seq ASC;

-- name: ListStreamEventsAfter :many
SELECT seq, session_id, stream_id, turn_id, kind, payload_json, created_at,
       secret_tool_call_id, secret_uncertain_after_seq
FROM stream_events
WHERE session_id = ? AND seq > ?
ORDER BY seq ASC;

-- name: ListStreamEventsAfterLimit :many
SELECT seq, session_id, stream_id, turn_id, kind, payload_json, created_at,
       secret_tool_call_id, secret_uncertain_after_seq
FROM stream_events
WHERE session_id = ? AND seq > ?
ORDER BY seq ASC
LIMIT ?;

-- name: HasSessionOrQueueEventsAfter :one
SELECT CAST(
    CASE WHEN EXISTS (
        SELECT 1
        FROM stream_events
        WHERE session_id = ?
          AND seq > ?
          AND kind IN ('session', 'queue')
    ) THEN 1 ELSE 0 END
AS INTEGER) AS has_newer;

-- name: GetMessageEventTurnByAttempt :one
SELECT seq, stream_id, turn_id, payload_json
FROM stream_events
WHERE session_id = ?
  AND kind = 'message'
  AND CAST(json_extract(payload_json, '$.deliveryAttemptId') AS TEXT) = CAST(sqlc.arg(attempt_id) AS TEXT)
ORDER BY seq DESC
LIMIT 1;

-- name: GetRegisteredDeliveryEvidenceSeq :one
SELECT seq
FROM stream_events
WHERE session_id = sqlc.arg(session_id)
  AND seq > sqlc.arg(after_seq)
  AND stream_id = sqlc.arg(stream_id)
  AND turn_id = sqlc.arg(turn_id)
  AND kind = 'turn'
  AND CAST(json_extract(payload_json, '$.deliveryAttemptId') AS TEXT) = CAST(sqlc.arg(attempt_id) AS TEXT)
  AND json_extract(payload_json, '$.deliveryEvidence') = 'registered'
ORDER BY seq ASC
LIMIT 1;

-- name: ListSubagentTurnsAheadOfLifecycle :many
SELECT native.seq, native.session_id, native.stream_id, native.turn_id, native.created_at,
       CAST(json_extract(native.payload_json, '$.status') AS TEXT) AS status
FROM streams child
JOIN stream_events native ON native.seq = (
    SELECT event.seq
    FROM stream_events event
    WHERE event.stream_id = child.id
      AND event.session_id = child.session_id
      AND event.kind = 'turn'
      AND event.turn_id <> ''
      AND CASE WHEN json_valid(event.payload_json) THEN
          json_extract(event.payload_json, '$.deliveryAttemptId') IS NULL
          AND json_extract(event.payload_json, '$.deliveryEvidence') IS NULL
          AND json_extract(event.payload_json, '$.status') IN ('started', 'completed', 'interrupted', 'failed')
      ELSE 0 END
    ORDER BY event.seq DESC
    LIMIT 1
)
WHERE child.role = 'subagent'
  AND child.status <> CASE json_extract(native.payload_json, '$.status')
    WHEN 'started' THEN 'running'
    ELSE json_extract(native.payload_json, '$.status')
  END
  AND native.seq > coalesce((
    SELECT event.seq
    FROM stream_events event
    WHERE event.stream_id = child.id
      AND event.session_id = child.session_id
      AND event.kind = 'stream'
    ORDER BY event.seq DESC
    LIMIT 1
  ), 0)
ORDER BY native.seq;

-- name: GetLatestSubagentTurnToInterrupt :one
WITH last_started AS (
    SELECT session_id, stream_id, turn_id
    FROM stream_events
    WHERE session_id = sqlc.arg(session_id)
      AND stream_id = sqlc.arg(stream_id)
      AND turn_id <> ''
      AND kind = 'turn'
      AND json_extract(payload_json, '$.deliveryAttemptId') IS NULL
      AND json_extract(payload_json, '$.deliveryEvidence') IS NULL
      AND json_extract(payload_json, '$.status') = 'started'
    ORDER BY seq DESC
    LIMIT 1
)
SELECT started.turn_id
FROM last_started started
WHERE NOT EXISTS (
    SELECT 1
    FROM stream_events terminal
    WHERE terminal.session_id = started.session_id
      AND terminal.stream_id = started.stream_id
      AND terminal.turn_id = started.turn_id
      AND terminal.kind = 'turn'
      AND json_extract(terminal.payload_json, '$.deliveryAttemptId') IS NULL
      AND json_extract(terminal.payload_json, '$.status') IN ('completed', 'interrupted', 'failed', 'uncertain')
);

-- name: GetLatestRootTurnToInterrupt :one
WITH last_turn AS (
    SELECT turn_id
    FROM stream_events
    WHERE session_id = sqlc.arg(session_id)
      AND stream_id = sqlc.arg(stream_id)
      AND turn_id <> ''
      AND kind = 'message'
      AND json_extract(payload_json, '$.role') = 'user'
      AND json_extract(payload_json, '$.deliveryAttemptId') IS NOT NULL
    ORDER BY seq DESC
    LIMIT 1
)
SELECT se.turn_id
FROM stream_events se
WHERE se.session_id = sqlc.arg(session_id)
  AND se.stream_id = sqlc.arg(stream_id)
  AND se.turn_id = (SELECT last_turn.turn_id FROM last_turn)
  AND se.kind = 'turn'
  AND json_extract(se.payload_json, '$.status') = 'started'
  AND json_extract(se.payload_json, '$.deliveryEvidence') IS NULL
  AND (
      json_extract(se.payload_json, '$.deliveryAttemptId') IS NULL
      OR json_extract(se.payload_json, '$.deliveryState') = 'delivered'
  )
  AND NOT EXISTS (
      SELECT 1
      FROM stream_events terminal
      WHERE terminal.session_id = se.session_id
        AND terminal.stream_id = se.stream_id
        AND terminal.turn_id = se.turn_id
        AND terminal.kind = 'turn'
        AND json_extract(terminal.payload_json, '$.deliveryAttemptId') IS NULL
        AND json_extract(terminal.payload_json, '$.status') IN ('completed', 'interrupted', 'failed', 'uncertain')
  )
LIMIT 1;
