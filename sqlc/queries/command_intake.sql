-- name: GetCommandIntake :one
SELECT * FROM command_intake WHERE command_id = ?;

-- name: HasOldCommandKey :one
SELECT EXISTS(SELECT 1 FROM command_receipts WHERE command_receipts.command_id = sqlc.arg(command_key))
    OR EXISTS(SELECT 1 FROM deleted_command_keys WHERE deleted_command_keys.command_id = sqlc.arg(command_key))
    OR EXISTS(SELECT 1 FROM deleted_create_commands WHERE deleted_create_commands.command_id = sqlc.arg(command_key)) AS occupied;

-- name: GetDeletedCommandKey :one
SELECT 1 FROM deleted_command_keys WHERE command_id = ? AND operation = ? AND target_id = ?;

-- name: PreserveDeletedCommandKeys :exec
INSERT INTO deleted_command_keys (command_id, operation, target_id)
SELECT old.command_id, old.operation, old.target_id
FROM command_receipts AS old WHERE old.session_id = ?
ON CONFLICT DO NOTHING;

-- name: InsertCommandIntake :exec
INSERT INTO command_intake (
    command_id, node_id, node_epoch, operation, session_id, fingerprint, state, result_id,
    attempt_id, delivery_state, seq, reason, target_deleted, created_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: MarkCommandTargetsDeleted :exec
UPDATE command_intake
SET target_deleted = 1,
    delivery_state = COALESCE((SELECT state FROM delivery_attempts WHERE attempt_id = command_intake.attempt_id), delivery_state)
WHERE command_intake.session_id = ?;
