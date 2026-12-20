-- name: ScheduleAccess :one
SELECT * FROM session_schedule_access WHERE session_id = ?;

-- name: ProtectedSessions :many
SELECT session_id FROM session_schedule_access WHERE analysis<>'';

-- name: SettleAnalysis :exec
UPDATE session_schedules
SET watch=json_remove(json_set(watch, '$.Grant.remaining',
    json_extract(watch, '$.Grant.remaining') - CAST(sqlc.arg(charge) AS INTEGER)), '$.Grant.pending')
-- Legacy attempts ran in the owner. Isolated deliveries are linked by
-- rule_id even after the background conversation is gone.
WHERE (session_schedules.session_id=sqlc.arg(session_id) OR id=(
 SELECT p.rule_id FROM playbook_attempts p WHERE p.attempt_id=sqlc.arg(attempt_id)
)) AND watch<>''
 AND json_extract(watch, '$.Grant.pending')=sqlc.arg(attempt_id);

-- name: FinishPlaybookAttempt :exec
UPDATE playbook_attempts SET charge=? WHERE attempt_id=? AND charge IS NULL;

-- name: SettleDeletedPlaybookAttempts :many
-- Deletion keeps the intake, but cascades the target's delivery attempts.
-- A missing receipt cannot prove that no write occurred.
UPDATE playbook_attempts
SET charge=CASE WHEN EXISTS (
 SELECT 1 FROM command_intake c
 WHERE c.attempt_id=playbook_attempts.attempt_id AND c.attempt_id<>''
 AND c.operation='submit_input' AND c.target_deleted=1
 AND (c.delivery_state='not_sent' OR (c.delivery_state='dispatching' AND c.write_possible=0))
) THEN 0 ELSE 1 END
WHERE charge IS NULL AND attempt_id IN (
 SELECT c.attempt_id FROM command_intake c
 WHERE c.session_id=sqlc.arg(session_id) AND c.target_deleted=1 AND c.attempt_id<>''
 UNION ALL
 -- Only startup recovery inspects reservations for all sessions.
 SELECT p.attempt_id FROM playbook_attempts p WHERE sqlc.arg(session_id)='' AND p.charge IS NULL
) AND NOT EXISTS (
 SELECT 1 FROM delivery_attempts d WHERE d.attempt_id=playbook_attempts.attempt_id
) RETURNING attempt_id,charge;

-- name: ExhaustedPlaybooks :many
-- An empty attempt ID selects all rules only at startup. On normal delivery
-- the primary key restricts the work to at most one rule.
SELECT s.id, s.session_id FROM session_schedules s
WHERE s.id IN (
 SELECT p.rule_id FROM playbook_attempts p WHERE p.attempt_id=sqlc.arg(attempt_id)
 UNION ALL
 SELECT r.id FROM session_schedules r WHERE sqlc.arg(attempt_id)=''
)
AND s.state='active' AND s.playback<>''
AND json_extract(s.playback,'$.Grant.revoked')=0
AND (SELECT COUNT(*) FROM playbook_attempts p WHERE p.rule_id=s.id AND p.charge=1)
    >= json_extract(s.playback,'$.Grant.limit')
AND NOT EXISTS (SELECT 1 FROM playbook_attempts p WHERE p.rule_id=s.id AND p.charge IS NULL);

-- name: PauseExhaustedPlaybook :exec
UPDATE session_schedules SET state='paused', due_at=0, alert='analysis_limit', seq=? WHERE id=?;

-- name: SignalAnalysisChange :exec
UPDATE session_schedule_access SET seq=sqlc.arg(seq)
WHERE (session_schedule_access.session_id=sqlc.arg(session_id) AND (analysis<>'' OR EXISTS (
 -- In the original chat, invalidate stale dismissals on the outcome only.
 -- A start receipt can race the agent's first schedule edit.
 SELECT 1 FROM stream_events e JOIN session_schedule_results r ON r.session_id=e.session_id
 WHERE e.seq=sqlc.arg(seq) AND e.session_id=sqlc.arg(session_id) AND e.kind='turn'
   AND CASE WHEN json_valid(e.payload_json) THEN json_extract(e.payload_json,'$.status')<>'started' END
   AND r.signal='changed'
   AND json_extract(r.result,'$.analysis.turnId') IS NOT NULL
   AND CAST(json_extract(r.result,'$.analysis.turnId') AS TEXT)=e.turn_id
))) OR session_schedule_access.session_id=(
 SELECT json_extract(background,'$.ownerSessionId') FROM session_schedule_access a
 WHERE a.session_id=sqlc.arg(session_id) AND background<>''
);

-- name: PreserveInboxWarning :exec
-- Only a still-visible inbox warning needs to move to the owner when the
-- background card disappears. The receipt survives deletion of the target.
UPDATE session_schedule_results SET signal='changed'
WHERE signal='background' AND seq=(
 SELECT json_extract(a.background,'$.resultSeq') FROM session_schedule_access a
 WHERE a.session_id=sqlc.arg(session_id) AND a.background<>''
) AND EXISTS (
 SELECT 1 FROM command_intake c
 WHERE c.session_id=sqlc.arg(session_id) AND c.target_deleted=1 AND c.operation='submit_input'
 AND c.attempt_id<>'' AND c.attempt_id=CAST(json_extract(result,'$.analysis.attemptId') AS TEXT)
 AND (c.delivery_state='uncertain' OR (c.delivery_state='dispatching' AND c.write_possible=1))
);

-- name: DetachDeletedAnalysis :exec
-- A single-destination rule may start a new history only with a fresh grant.
-- Inbox positions are tombstones and must keep counting toward the limit.
UPDATE session_schedules SET seq=sqlc.arg(seq),
 state=CASE WHEN playback<>'' AND state='active' THEN 'paused' ELSE state END,
 due_at=CASE WHEN playback<>'' THEN 0 ELSE due_at END,
 watch=CASE WHEN watch<>'' THEN json_remove(json_set(watch,'$.Grant.revoked',json('true')),'$.AnalysisSessionID') ELSE watch END,
 playback=CASE WHEN playback<>'' THEN json_remove(json_set(playback,'$.Grant.revoked',json('true')),'$.SessionID') ELSE playback END
WHERE id=(
 SELECT json_extract(a.background,'$.ruleId') FROM session_schedule_access a
 WHERE a.session_id=sqlc.arg(session_id) AND a.background<>''
) AND (json_extract(NULLIF(watch,''),'$.AnalysisSessionID')=sqlc.arg(session_id)
 OR json_extract(NULLIF(playback,''),'$.SessionID')=sqlc.arg(session_id));

-- name: RecordScheduleChange :exec
INSERT INTO session_schedule_access(session_id, node_id, node_epoch, enabled, seq)
VALUES (?, ?, ?, ?, ?)
ON CONFLICT(session_id) DO UPDATE SET node_id=excluded.node_id, node_epoch=excluded.node_epoch,
 enabled=excluded.enabled, seq=excluded.seq;

-- name: NextSchedule :one
WITH deferred AS (SELECT CAST(sqlc.arg(sleeping) AS TEXT) AS revisions)
SELECT r.*, a.seq AS access_seq
FROM session_schedules r
JOIN session_schedule_access a ON a.session_id=r.session_id
JOIN node_meta n ON a.node_id=n.node_id AND a.node_epoch=n.node_epoch
JOIN sessions s ON s.id=r.session_id
WHERE a.enabled=1 AND s.deleted_at IS NULL AND s.archived_at IS NULL
  AND s.kind='user' AND r.state='active'
  AND (r.id, a.seq) NOT IN (SELECT key, value FROM deferred, json_each(deferred.revisions))
  AND CASE WHEN json_extract(r.spec, '$.reviewUrl') IS NOT NULL THEN 'github'
           WHEN r.watch <> '' THEN 'git' ELSE 'timer' END = sqlc.arg(lane)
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
INSERT INTO session_schedules(id, session_id, spec, state, due_at, alert, seq, watch)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET spec=excluded.spec, state=excluded.state, due_at=excluded.due_at,
 alert=excluded.alert, seq=excluded.seq, watch=excluded.watch
WHERE session_schedules.session_id=excluded.session_id;

-- name: AddScheduleResult :exec
INSERT INTO session_schedule_results(seq,session_id,result,watch_id,signal) VALUES (?, ?, ?, ?, ?);

-- name: ListScheduleResults :many
SELECT seq, result FROM session_schedule_results WHERE session_id=sqlc.arg(session_id)
 AND (CAST(sqlc.arg(before_seq) AS INTEGER)=0 OR seq<sqlc.arg(before_seq)) ORDER BY seq DESC LIMIT 100;

-- name: ScheduleWatchResult :one
SELECT result FROM session_schedule_results WHERE session_id=? AND watch_id=? AND seq=?;

-- name: SaveWatchMark :exec
UPDATE session_schedule_results SET result=sqlc.arg(result), signal=CASE WHEN CAST(sqlc.arg(hide) AS INTEGER) THEN '' ELSE signal END
WHERE seq=sqlc.arg(seq) AND session_id=sqlc.arg(session_id) AND watch_id=sqlc.arg(watch_id);

-- name: SetWatchAlert :exec
UPDATE session_schedules SET alert=?, seq=? WHERE session_id=? AND id=? AND (watch<>'' OR json_extract(spec,'$.work') IS NOT NULL OR (playback<>'' AND json_extract(spec,'$.bindingId') IS NULL AND alert<>'analysis_limit'));

-- name: ClearWatchFailure :exec
UPDATE session_schedule_results SET signal='', result=json_set(result,'$.hidden',json('true'))
WHERE watch_id=? AND signal='unavailable';

-- name: WatchAlert :one
SELECT signal FROM session_schedule_results WHERE watch_id=? AND signal<>''
ORDER BY (signal='unavailable') DESC, seq DESC LIMIT 1;

-- name: WakeWatches :exec
UPDATE session_schedules SET due_at=0 WHERE state='active' AND watch<>'' AND (CAST(sqlc.arg(owner) AS TEXT)='' OR session_id=sqlc.arg(owner));

-- name: DeferWatchPoll :exec
UPDATE session_schedules SET due_at=?, watch=? WHERE session_id=? AND id=?;

-- name: InvalidateScheduleChecks :exec
UPDATE session_schedule_access SET seq=? WHERE session_id=?;

-- name: ListScheduleSignals :many
SELECT a.session_id, a.seq, a.analysis, a.background,
 CAST(COALESCE((
   SELECT json_set(r.result,'$.seq',r.seq) FROM session_schedule_results r
   LEFT JOIN delivery_attempts d ON d.attempt_id=CAST(json_extract(r.result,'$.analysis.attemptId') AS TEXT)
   WHERE r.session_id=a.session_id AND r.signal='changed'
    AND json_extract(r.result,'$.analysis.turnId') IS NOT NULL
    AND (
      EXISTS (
        -- Seek one turn. Scanning a target's past failures once per unread result is quadratic.
        SELECT 1 FROM stream_events e INDEXED BY analysis_turn
        WHERE e.session_id=COALESCE(json_extract(r.result,'$.targetSessionId'),r.session_id)
         AND e.turn_id=CAST(json_extract(r.result,'$.analysis.turnId') AS TEXT)
         AND e.kind='turn' AND CASE WHEN json_valid(e.payload_json)
           THEN json_extract(e.payload_json,'$.status') IN ('failed','interrupted','uncertain')
            AND COALESCE(json_extract(e.payload_json,'$.deliveryState'),'') IN ('','uncertain')
            AND json_extract(e.payload_json,'$.deliveryEvidence') IS NULL
           ELSE 0 END
      )
      OR (
        d.attempt_id IS NULL AND COALESCE(json_extract(r.result,'$.analysis.attemptId'),'')<>''
        AND NOT EXISTS (
          SELECT 1 FROM command_intake c
          WHERE c.attempt_id=CAST(json_extract(r.result,'$.analysis.attemptId') AS TEXT)
           AND c.attempt_id<>''
           AND c.session_id=COALESCE(json_extract(r.result,'$.targetSessionId'),r.session_id)
           AND c.operation='submit_input' AND c.target_deleted=1
           AND (c.delivery_state IN ('delivered','not_sent')
                OR (c.delivery_state='dispatching' AND c.write_possible=0))
        )
      )
      OR (r.watch_id='' AND d.state='not_sent'
          AND d.session_id=COALESCE(json_extract(r.result,'$.targetSessionId'),r.session_id))
    )
   ORDER BY (r.watch_id='' AND COALESCE(d.state,'')='not_sent') ASC, +r.seq DESC LIMIT 1),(
   SELECT CASE WHEN json_extract(result,'$.analysis') IS NULL THEN '' ELSE json_set(result,'$.seq',seq) END
   FROM session_schedule_results
   -- Scope ordinary results to the displayed rule and use the partial watch index.
   WHERE watch_id=shown.id AND session_id=a.session_id AND signal<>'' AND signal='changed'
   ORDER BY seq DESC LIMIT 1),
   CASE WHEN a.background<>'' THEN (
    SELECT json_set(result,'$.seq',seq) FROM session_schedule_results
    WHERE seq=json_extract(a.background,'$.resultSeq') AND signal='background') END,'') AS TEXT) AS run,
 CAST(COALESCE(shown.alert,
   CASE WHEN a.background<>'' AND EXISTS(
     SELECT 1 FROM session_schedule_results WHERE seq=json_extract(a.background,'$.resultSeq') AND signal='background'
   ) THEN 'changed' END, '') AS TEXT) AS alert
FROM session_schedule_access a
LEFT JOIN session_schedules shown ON shown.id=(
 SELECT r.id FROM session_schedules r
 WHERE r.session_id=a.session_id AND r.alert<>''
 ORDER BY (r.alert='unavailable') DESC, r.seq DESC LIMIT 1)
WHERE a.session_id IN (sqlc.arg(target), sqlc.arg(owner)) OR sqlc.arg(target) = '';

-- name: ScheduleTurnMessages :many
SELECT payload_json FROM stream_events
WHERE session_id = ? AND stream_id = ? AND turn_id = ? AND kind = 'message'
  AND json_extract(payload_json, '$.role') = 'user'
LIMIT 2;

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
