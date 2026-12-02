-- name: GetCommandReceipt :one
SELECT command_id, session_id, operation, target_id, body_hash, result_json, created_at
FROM command_receipts
WHERE command_id = ? AND operation = ? AND target_id = ?;

-- name: InsertCommandReceipt :exec
INSERT INTO command_receipts (
    command_id, session_id, operation, target_id, body_hash, result_json, created_at
) VALUES (
    ?, ?, ?, ?, ?, ?, ?
);

-- name: InsertDeliveryAttempt :exec
INSERT INTO delivery_attempts (
    attempt_id, session_id, source_kind, source_id, source_version,
    state, error_code, created_at, finished_at
) VALUES (
    ?, ?, ?, ?, ?,
    ?, ?, ?, ?
);

-- name: GetDeliveryAttempt :one
SELECT attempt_id, session_id, source_kind, source_id, source_version,
       state, error_code, created_at, finished_at
FROM delivery_attempts
WHERE attempt_id = ?;

-- name: UpdateDeliveryAttemptState :execrows
UPDATE delivery_attempts
SET state = ?, error_code = ?, finished_at = ?
WHERE attempt_id = ?;

-- name: MarkDispatchingAttemptsUncertain :execrows
UPDATE delivery_attempts
SET
    state = 'uncertain',
    error_code = CASE WHEN error_code = '' THEN 'process_restarted' ELSE error_code END,
    finished_at = ?
WHERE state = 'dispatching';
