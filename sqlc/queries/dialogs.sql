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
SET state = 'uncertain', resolved_at = ?
WHERE state = 'answering';

-- name: MarkPendingDialogsExpired :execrows
UPDATE dialogs
SET state = 'expired', resolved_at = ?
WHERE state = 'pending';
