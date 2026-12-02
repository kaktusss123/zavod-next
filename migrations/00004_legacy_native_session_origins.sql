-- +goose Up
-- +goose StatementBegin

-- Before native_session_origins existed, the local launch wrote the first
-- native ID as a root-session snapshot with a positive launch ID. CreateSession
-- wrote an earlier snapshot with an empty native ID and no launch. The nested
-- Session fields in both snapshots (and in the optional receipt) are Go field names.
WITH candidates AS (
    SELECT s.*
    FROM sessions s
    WHERE s.harness = 'codex'
      AND s.native_session_id <> ''
      AND s.deleted_at IS NULL
      AND NOT EXISTS (
          SELECT 1 FROM native_session_origins o WHERE o.session_id = s.id
      )
      AND NOT EXISTS (
          SELECT 1 FROM sessions other
          WHERE other.id <> s.id AND other.harness = s.harness
            AND other.native_session_id = s.native_session_id
      )
      AND NOT EXISTS (
          SELECT 1 FROM delivery_attempts a
          WHERE a.session_id = s.id AND a.state <> 'not_sent'
      )
), events AS (
    SELECT e.session_id, e.seq, e.stream_id, e.turn_id, e.kind, e.created_at,
           CASE WHEN json_valid(e.payload_json) THEN e.payload_json ELSE '{}' END AS payload
    FROM stream_events e
    JOIN candidates s ON s.id = e.session_id
), snapshots AS (
    SELECT e.*,
           json_extract(payload, '$.session.ID') AS snapshot_id,
           json_extract(payload, '$.session.Harness') AS harness,
           json_extract(payload, '$.session.CreatedAt') AS session_created_at,
           json_extract(payload, '$.session.NativeSessionID') AS native_id,
           json_extract(payload, '$.session.ActiveLaunchID') AS launch_id
    FROM events e
    WHERE kind = 'session' AND json_extract(payload, '$.action') = 'updated'
), origins AS (
    SELECT s.id,
           (SELECT MIN(seq) FROM events WHERE session_id = s.id) AS create_seq,
           (SELECT MIN(seq) FROM snapshots WHERE session_id = s.id AND native_id <> '') AS open_seq
    FROM candidates s
)
INSERT INTO native_session_origins (session_id, native_session_id)
SELECT s.id, s.native_session_id
FROM candidates s
JOIN origins o ON o.id = s.id
JOIN snapshots initial ON initial.session_id = s.id AND initial.seq = o.create_seq
JOIN snapshots opened ON opened.session_id = s.id AND opened.seq = o.open_seq
WHERE initial.seq < opened.seq
  AND initial.created_at = s.created_at
  AND initial.native_id = ''
  AND initial.launch_id = 0
  AND json_extract(initial.payload, '$.session.Status') = 'idle'
  AND opened.native_id = s.native_session_id
  AND typeof(opened.launch_id) = 'integer'
  AND opened.launch_id BETWEEN 1 AND s.active_launch_id
  AND NOT EXISTS (
      SELECT 1 FROM snapshots u
      WHERE u.session_id = s.id
        AND (u.snapshot_id IS NOT s.id
          OR json_extract(u.payload, '$.kind') IS NOT 'session'
          OR u.harness IS NOT s.harness
          OR u.session_created_at IS NOT s.created_at
          OR u.stream_id <> s.id || ':root'
          OR u.turn_id <> ''
          OR u.native_id IS NOT (CASE WHEN u.seq < opened.seq THEN '' ELSE s.native_session_id END))
  )
  AND NOT EXISTS (
      SELECT 1 FROM command_receipts c
      WHERE c.session_id = s.id AND c.operation = 'create_session'
        AND (c.target_id <> '' OR c.created_at <> s.created_at OR CASE
            WHEN json_valid(c.result_json) THEN
                json_extract(c.result_json, '$.ID') IS NOT s.id
                OR json_extract(c.result_json, '$.Harness') IS NOT s.harness
                OR json_extract(c.result_json, '$.CreatedAt') IS NOT s.created_at
                OR json_extract(c.result_json, '$.NativeSessionID') IS NOT ''
                OR json_extract(c.result_json, '$.ActiveLaunchID') IS NOT 0
            ELSE TRUE END)
  )
  AND NOT EXISTS (
      SELECT 1 FROM events e
      WHERE e.session_id = s.id
        AND (
            (e.kind = 'session' AND json_extract(e.payload, '$.action')
                IS NOT 'updated' AND json_extract(e.payload, '$.action')
                IS NOT 'project_attached' AND json_extract(e.payload, '$.action')
                IS NOT 'project_detached')
            OR (e.kind NOT IN ('session', 'queue') AND NOT EXISTS (
                SELECT 1 FROM delivery_attempts a
                WHERE a.session_id = s.id AND a.state = 'not_sent'
                  AND a.attempt_id = json_extract(e.payload, '$.deliveryAttemptId')
            ))
        )
  );

-- +goose StatementEnd

-- +goose Down
-- The inferred provenance is valid in the preceding schema as well.
SELECT 1;
