-- name: UpsertStream :one
INSERT INTO streams (
    id, session_id, parent_stream_id, parent_tool_call_id, role,
    title, harness, model_id, status, started_at, finished_at
) VALUES (
    ?, ?, ?, ?, ?,
    ?, ?, ?, ?, ?, ?
)
ON CONFLICT(id) DO UPDATE SET
    parent_stream_id = excluded.parent_stream_id,
    parent_tool_call_id = excluded.parent_tool_call_id,
    role = excluded.role,
    title = excluded.title,
    harness = excluded.harness,
    model_id = excluded.model_id,
    status = excluded.status,
    finished_at = excluded.finished_at
WHERE streams.session_id = excluded.session_id
  AND (streams.parent_stream_id IS NOT excluded.parent_stream_id
    OR streams.parent_tool_call_id IS NOT excluded.parent_tool_call_id
    OR streams.role IS NOT excluded.role
    OR streams.title IS NOT excluded.title
    OR streams.harness IS NOT excluded.harness
    OR streams.model_id IS NOT excluded.model_id
    OR streams.status IS NOT excluded.status
    OR streams.finished_at IS NOT excluded.finished_at)
RETURNING *;

-- name: ListStreamsBySession :many
SELECT id, session_id, parent_stream_id, parent_tool_call_id, role,
       title, harness, model_id, status, started_at, finished_at
FROM streams
WHERE session_id = ?
ORDER BY started_at ASC, id ASC;

-- name: InterruptSubagentStream :one
UPDATE streams
SET status = 'interrupted', finished_at = ?
WHERE session_id = ? AND id = ? AND role = 'subagent' AND status = 'running'
RETURNING *;

-- name: InterruptRunningSubagents :many
UPDATE streams
SET status = 'interrupted', finished_at = ?
WHERE role = 'subagent' AND status = 'running'
RETURNING *;

-- name: InsertStreamEvent :exec
INSERT INTO stream_events (
    seq, session_id, stream_id, turn_id, kind, payload_json, created_at
) VALUES (
    ?, ?, ?, ?, ?, ?, ?
);

-- name: ListStreamEventsBySession :many
SELECT seq, session_id, stream_id, turn_id, kind, payload_json, created_at
FROM stream_events
WHERE session_id = ?
ORDER BY seq ASC;

-- name: ListStreamEventsAfter :many
SELECT seq, session_id, stream_id, turn_id, kind, payload_json, created_at
FROM stream_events
WHERE session_id = ? AND seq > ?
ORDER BY seq ASC;

-- name: ListStreamEventsAfterLimit :many
SELECT seq, session_id, stream_id, turn_id, kind, payload_json, created_at
FROM stream_events
WHERE session_id = ? AND seq > ?
ORDER BY seq ASC
LIMIT ?;

-- name: GetMessageEventTurnByAttempt :one
SELECT stream_id, turn_id, payload_json
FROM stream_events
WHERE session_id = ?
  AND kind = 'message'
  AND CAST(json_extract(payload_json, '$.deliveryAttemptId') AS TEXT) = CAST(sqlc.arg(attempt_id) AS TEXT)
ORDER BY seq DESC
LIMIT 1;

-- name: GetLatestSubagentTurnToInterrupt :one
WITH last_started AS (
    SELECT session_id, stream_id, turn_id
    FROM stream_events
    WHERE session_id = sqlc.arg(session_id)
      AND stream_id = sqlc.arg(stream_id)
      AND turn_id <> ''
      AND kind = 'turn'
      AND json_extract(payload_json, '$.deliveryAttemptId') IS NULL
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
