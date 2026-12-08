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
    attempt_id, delivery_state, seq, reason, target_deleted, created_at, fence
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: MarkCommandTargetsDeleted :exec
UPDATE command_intake
SET target_deleted = 1,
    delivery_state = COALESCE((SELECT state FROM delivery_attempts WHERE attempt_id = command_intake.attempt_id), delivery_state)
WHERE command_intake.session_id = ?;

-- name: GetSessionIntakeFence :one
SELECT intake_fence FROM sessions WHERE id = ? AND deleted_at IS NULL;

-- name: MarkCommandWritePossible :execrows
UPDATE command_intake
SET write_possible = 1
WHERE command_id = ? AND write_possible = 0 AND target_deleted = 0
  AND (state = 'accepted' OR (state = 'applied' AND operation = 'submit_input' AND attempt_id <> '' AND result_id <> ''))
  AND (session_id = '' OR fence = (
    SELECT intake_fence FROM sessions WHERE id = command_intake.session_id AND deleted_at IS NULL
  ));

-- name: ListPendingCommandWork :many
SELECT * FROM command_intake
WHERE target_deleted = 0 AND (
    (state = 'accepted' AND operation IN ('restart_session', 'upload_attachment'))
    OR (operation = 'submit_input' AND state IN ('accepted', 'applied') AND EXISTS (
        SELECT 1 FROM delivery_attempts a WHERE a.attempt_id = command_intake.attempt_id AND a.state = 'dispatching'
    ))
  )
ORDER BY created_at, command_id;

-- name: ListRunnableIntakeQueues :many
SELECT DISTINCT q.session_id FROM queued_messages AS q
JOIN sessions AS s ON s.id = q.session_id
JOIN node_meta AS n
WHERE q.state IN ('queued', 'dispatching') AND s.queue_paused = 0 AND s.deleted_at IS NULL
  AND EXISTS (
    SELECT 1 FROM command_intake AS c
    WHERE c.session_id = q.session_id AND c.node_id = n.node_id AND c.node_epoch = n.node_epoch
      AND (
        (c.operation = 'submit_input' AND c.command_id = q.intake_command_id AND c.result_id = q.id)
        OR (c.operation = 'resume_queue' AND c.state = 'applied')
      )
  );

-- name: ListRestoredIntakeQueues :many
SELECT DISTINCT q.session_id FROM queued_messages AS q
JOIN sessions AS s ON s.id = q.session_id
JOIN command_intake AS c
  ON q.intake_command_id = c.command_id AND c.session_id = q.session_id AND c.result_id = q.id
JOIN node_meta AS n ON n.node_id <> c.node_id OR n.node_epoch <> c.node_epoch
WHERE q.state IN ('queued', 'paused', 'dispatching') AND s.queue_paused = 0 AND s.deleted_at IS NULL AND c.operation = 'submit_input'
  AND NOT EXISTS (
    SELECT 1 FROM command_intake AS resumed
    WHERE resumed.session_id = q.session_id AND resumed.node_id = n.node_id AND resumed.node_epoch = n.node_epoch
      AND resumed.operation = 'resume_queue' AND resumed.state = 'applied' AND resumed.seq > c.seq
  );

-- name: CompleteStandaloneIntake :execrows
UPDATE command_intake SET state = sqlc.arg(next_state), reason = sqlc.arg(reason)
WHERE command_id = sqlc.arg(command_key) AND state = 'accepted' AND attempt_id = '' AND target_deleted = 0;

-- name: ListPendingPeerCommands :many
SELECT * FROM command_intake WHERE state = 'accepted' AND operation IN ('connect_peer', 'disconnect_peer');

-- name: BindQueuedCommandAttempt :one
UPDATE command_intake
SET attempt_id = sqlc.arg(attempt_id), write_possible = 0,
    fence = (SELECT intake_fence FROM sessions WHERE sessions.id = command_intake.session_id)
WHERE command_id = sqlc.arg(command_id) AND operation = 'submit_input' AND state = 'applied'
  AND session_id = sqlc.arg(session_id) AND result_id = sqlc.arg(message_id) AND target_deleted = 0
  AND EXISTS (
    SELECT 1 FROM node_meta AS n WHERE n.node_id = command_intake.node_id AND n.node_epoch = command_intake.node_epoch
  )
RETURNING node_id, node_epoch;

-- name: GetUnwrittenQueuedCommand :one
SELECT c.command_id, c.node_id, c.node_epoch, a.attempt_id, q.id AS message_id
FROM queued_messages AS q
JOIN command_intake AS c ON q.intake_command_id = c.command_id AND c.session_id = q.session_id AND c.result_id = q.id
JOIN delivery_attempts AS a ON a.attempt_id = c.attempt_id AND a.session_id = q.session_id AND a.source_id = q.id
JOIN sessions AS s ON s.id = q.session_id
JOIN node_meta AS n ON n.node_id = c.node_id AND n.node_epoch = c.node_epoch
WHERE q.session_id = ? AND q.state = 'dispatching' AND a.source_kind = 'queue' AND a.state = 'dispatching'
  AND c.operation = 'submit_input' AND c.write_possible = 0 AND c.fence = s.intake_fence AND c.target_deleted = 0
ORDER BY q.position, q.created_at
LIMIT 1;
