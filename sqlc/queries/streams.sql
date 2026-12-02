-- name: UpsertStream :exec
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
    finished_at = excluded.finished_at;

-- name: ListStreamsBySession :many
SELECT id, session_id, parent_stream_id, parent_tool_call_id, role,
       title, harness, model_id, status, started_at, finished_at
FROM streams
WHERE session_id = ?
ORDER BY started_at ASC, id ASC;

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
