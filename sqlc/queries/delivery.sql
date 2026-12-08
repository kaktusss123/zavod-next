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

-- name: MarkDispatchingAttemptsUncertain :many
UPDATE delivery_attempts
SET
    state = CASE WHEN EXISTS (
        SELECT 1 FROM command_intake c WHERE c.attempt_id = delivery_attempts.attempt_id AND c.write_possible = 0
    ) THEN 'not_sent' ELSE 'uncertain' END,
    error_code = CASE
        WHEN error_code <> '' THEN error_code
        WHEN EXISTS (
            SELECT 1 FROM command_intake c WHERE c.attempt_id = delivery_attempts.attempt_id AND c.write_possible = 0
        ) THEN 'target_restarted_before_write'
        ELSE 'process_restarted'
    END,
    finished_at = ?
WHERE state = 'dispatching'
  AND NOT EXISTS (
    SELECT 1 FROM command_intake AS c
    WHERE c.attempt_id = delivery_attempts.attempt_id
      AND c.operation = 'submit_input' AND c.write_possible = 0
  )
RETURNING attempt_id, session_id, source_kind, source_id, source_version, state, error_code, created_at, finished_at;

-- name: CanReplaceMissingNativeSession :one
WITH args AS (
    SELECT CAST(sqlc.arg(session_id) AS TEXT) AS session_id,
           CAST(sqlc.arg(pre_write_attempt_id) AS TEXT) AS pre_write_attempt_id
)
SELECT
    EXISTS (
        SELECT 1 FROM native_session_origins origin
        JOIN sessions s ON s.id = origin.session_id AND s.native_session_id = origin.native_session_id
        WHERE s.id = args.session_id
    )
    AND NOT EXISTS (
        SELECT 1 FROM delivery_attempts
        WHERE delivery_attempts.session_id = args.session_id
          AND state <> 'not_sent'
          AND NOT (attempt_id = args.pre_write_attempt_id AND source_kind = 'queue' AND state = 'dispatching')
    )
    AND NOT EXISTS (
        SELECT 1 FROM stream_events e
        WHERE e.session_id = args.session_id
          AND e.kind NOT IN ('session', 'queue')
          AND NOT EXISTS (
              SELECT 1 FROM delivery_attempts a
              WHERE a.session_id = e.session_id
                AND a.attempt_id = json_extract(e.payload_json, '$.deliveryAttemptId')
                AND (a.state = 'not_sent' OR a.attempt_id = args.pre_write_attempt_id)
          )
    ) AS can_replace
FROM args;

-- name: HasQueuedAmbiguousAttempt :one
SELECT CAST(
    CASE WHEN EXISTS (
        SELECT 1
        FROM delivery_attempts
        WHERE session_id = ?
          AND source_kind = 'queue'
          AND source_id = ?
          AND state IN ('dispatching', 'uncertain')
    ) THEN 1 ELSE 0 END
AS INTEGER) AS has_ambiguous;
