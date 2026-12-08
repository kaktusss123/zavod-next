-- name: InsertDialog :exec
INSERT INTO dialogs (
    request_id, session_id, stream_id, kind, schema_json, payload_json,
    state, answer_json, created_at, resolved_at
) VALUES (
    ?, ?, ?, ?, ?, ?,
    ?, ?, ?, ?
);

-- name: GetDialogByRequestID :one
SELECT request_id, session_id, stream_id, kind, schema_json, payload_json,
       state, answer_json, created_at, resolved_at
FROM dialogs
WHERE request_id = ?;

-- name: GetDialogByRequestAndSession :one
SELECT request_id, session_id, stream_id, kind, schema_json, payload_json,
       state, answer_json, created_at, resolved_at
FROM dialogs
WHERE request_id = ? AND session_id = ?;

-- name: ListDialogsBySession :many
SELECT request_id, session_id, stream_id, kind, schema_json, payload_json,
       state, answer_json, created_at, resolved_at
FROM dialogs
WHERE session_id = ?
ORDER BY created_at ASC, request_id ASC;

-- name: ListDialogsBySessionAndStream :many
SELECT request_id, session_id, stream_id, kind, schema_json, payload_json,
       state, answer_json, created_at, resolved_at
FROM dialogs
WHERE session_id = ? AND stream_id = ?
ORDER BY created_at ASC, request_id ASC;

-- name: MarkDialogAnswering :execrows
UPDATE dialogs
SET state = 'answering', answer_json = ?
WHERE request_id = ? AND session_id = ? AND state = 'pending';

-- name: UpdateDialogResolved :execrows
UPDATE dialogs
SET state = ?, resolved_at = ?
WHERE request_id = ?;

-- name: MarkAnsweringDialogsUncertain :execrows
UPDATE dialogs
SET state = CASE WHEN EXISTS (
    SELECT 1 FROM delivery_attempts a JOIN command_intake c ON c.attempt_id = a.attempt_id
    WHERE a.session_id = dialogs.session_id AND a.source_id = dialogs.request_id
      AND a.source_kind = 'dialog' AND a.state = 'dispatching' AND c.write_possible = 0
) THEN 'failed' ELSE 'uncertain' END, resolved_at = ?
WHERE state = 'answering'
   OR EXISTS (
       SELECT 1 FROM delivery_attempts a
       WHERE a.source_kind = 'dialog' AND a.state = 'dispatching'
         AND a.session_id = dialogs.session_id AND a.source_id = dialogs.request_id
   );

-- name: MarkPendingDialogsExpired :many
UPDATE dialogs
SET state = 'expired', resolved_at = ?
WHERE state = 'pending'
RETURNING request_id, session_id, stream_id, kind, schema_json, payload_json,
          state, answer_json, created_at, resolved_at;
