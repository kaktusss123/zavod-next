-- name: ScheduleAccess :one
SELECT * FROM session_schedule_access WHERE session_id = ?;

-- name: RecordScheduleChange :exec
INSERT INTO session_schedule_access(session_id, node_id, node_epoch, enabled, seq)
VALUES (?, ?, ?, ?, ?)
ON CONFLICT(session_id) DO UPDATE SET node_id=excluded.node_id, node_epoch=excluded.node_epoch,
 enabled=excluded.enabled, seq=excluded.seq;

-- name: NextSchedule :one
SELECT r.*, a.seq AS access_seq
FROM session_schedules r
JOIN session_schedule_access a ON a.session_id=r.session_id
JOIN node_meta n ON a.node_id=n.node_id AND a.node_epoch=n.node_epoch
JOIN sessions s ON s.id=r.session_id
WHERE a.enabled=1 AND s.deleted_at IS NULL AND s.archived_at IS NULL
  AND s.kind='user' AND r.state='active'
ORDER BY r.due_at, r.id LIMIT 1;

-- name: ListSchedules :many
SELECT main.* FROM session_schedules main
WHERE main.session_id=sqlc.arg(session_id)
  AND (state IN ('active','paused') OR alert<>'' OR main.id IN (
    SELECT recent.id FROM session_schedules recent WHERE recent.session_id=sqlc.arg(session_id)
    ORDER BY recent.seq DESC LIMIT 50
  ))
ORDER BY seq DESC;

-- name: WriteSchedule :execrows
INSERT INTO session_schedules(id, session_id, spec, state, due_at, alert, seq)
VALUES (?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET spec=excluded.spec, state=excluded.state, due_at=excluded.due_at,
 alert=excluded.alert, seq=excluded.seq
WHERE session_schedules.session_id=excluded.session_id;

-- name: AddScheduleResult :exec
INSERT INTO session_schedule_results(seq,session_id,result) VALUES (?, ?, ?);

-- name: ListScheduleResults :many
SELECT result FROM session_schedule_results WHERE session_id=? ORDER BY seq DESC LIMIT 100;

-- name: ListScheduleSignals :many
SELECT a.session_id, a.seq,
 CAST(COALESCE((SELECT r.alert FROM session_schedules r
   WHERE r.session_id=a.session_id AND r.alert<>''
   ORDER BY (r.alert='unavailable') DESC, r.seq DESC LIMIT 1),'') AS TEXT) AS alert
FROM session_schedule_access a
WHERE sqlc.arg(target) = '' OR a.session_id=sqlc.arg(target);

-- name: ScheduleToolName :one
SELECT CAST(json_extract(payload_json, '$.name') AS TEXT) AS name
FROM stream_events
WHERE stream_id = sqlc.arg(stream_id) AND turn_id = sqlc.arg(turn_id)
  AND session_id = sqlc.arg(session_id)
  AND kind = 'tool_call' AND CASE WHEN json_valid(payload_json)
      THEN json_extract(payload_json, '$.name') IN ('zavod_schedules', 'zavod_schedule_change')
      ELSE 0 END
  AND json_extract(payload_json, '$.toolCallId') = sqlc.arg(tool_call_id)
LIMIT 1;
