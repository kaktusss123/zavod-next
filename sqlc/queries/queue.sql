-- name: GetNextQueuePosition :one
SELECT CAST(COALESCE(MAX(position), 0) + 1 AS INTEGER) AS next_pos
FROM queued_messages
WHERE session_id = ?;

-- name: InsertQueuedMessage :exec
INSERT INTO queued_messages (
    id, session_id, position, intake_command_id, version,
    text, attachments_json, secret_files_json, origin, state, created_at, updated_at
) VALUES (
    ?, ?, ?, ?, ?,
    ?, ?, ?, ?, ?, ?, ?
);

-- name: GetQueuedMessage :one
SELECT id, session_id, position, intake_command_id, version,
       text, attachments_json, state, created_at, updated_at, secret_files_json, origin
FROM queued_messages
WHERE id = ? AND session_id = ?;

-- name: ListQueuedMessagesBySession :many
SELECT id, session_id, position, intake_command_id, version,
       text, attachments_json, state, created_at, updated_at, secret_files_json, origin
FROM queued_messages
WHERE session_id = ?
ORDER BY position ASC, created_at ASC;

-- name: CountQueuedMessagesBySession :one
SELECT CAST(COUNT(*) AS INTEGER) AS queued_count
FROM queued_messages
WHERE session_id = ?;

-- name: FindCoalesceableSubagentWake :one
SELECT id, session_id, position, intake_command_id, version,
       text, attachments_json, state, created_at, updated_at, secret_files_json, origin
FROM queued_messages
WHERE session_id = ? AND origin = 'subagent_wake' AND state IN ('queued', 'paused')
ORDER BY position DESC, created_at DESC
LIMIT 1;

-- name: UpdateQueuedMessageText :execrows
UPDATE queued_messages
SET text = ?, state = ?, version = version + 1, updated_at = ?
WHERE id = ? AND session_id = ?;

-- name: UpdateQueuedMessageState :execrows
UPDATE queued_messages
SET state = ?, updated_at = ?
WHERE id = ? AND session_id = ?;

-- name: DeleteQueuedMessageByID :execrows
DELETE FROM queued_messages
WHERE id = ? AND session_id = ?;

-- name: ResumePausedQueuedMessages :execrows
UPDATE queued_messages
SET state = 'queued', updated_at = ?
WHERE session_id = ? AND state = 'paused';

-- name: GetFirstQueuedForDispatch :one
SELECT id, session_id, position, intake_command_id, version,
       text, attachments_json, state, created_at, updated_at, secret_files_json, origin
FROM queued_messages
WHERE session_id = ? AND state = 'queued'
ORDER BY position ASC, created_at ASC
LIMIT 1;

-- name: ClaimQueuedMessageByID :execrows
UPDATE queued_messages
SET state = 'dispatching', updated_at = ?
WHERE id = ? AND state = 'queued';

-- name: MarkDispatchingQueuedUncertain :execrows
UPDATE queued_messages
SET state = 'uncertain', updated_at = ?
WHERE state = 'dispatching' AND NOT EXISTS (
    SELECT 1 FROM delivery_attempts AS a
    JOIN command_intake AS c ON c.attempt_id = a.attempt_id
    WHERE a.session_id = queued_messages.session_id AND a.source_id = queued_messages.id
      AND a.source_kind = 'queue' AND a.state = 'dispatching' AND c.write_possible = 0
);
