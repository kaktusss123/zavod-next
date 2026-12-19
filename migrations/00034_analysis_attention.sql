-- +goose Up
-- A newer observation must not hide an unresolved failure. Keep the two
-- small sets searchable without decoding an entire session on each update.
-- Include kind in the lookup key to distinguish it from the general
-- session/sequence index, even before SQLite has collected statistics.
CREATE INDEX analysis_problem_turn ON stream_events(session_id, kind, seq DESC, turn_id)
WHERE kind='turn' AND CASE WHEN json_valid(payload_json)
  THEN json_extract(payload_json,'$.status') IN ('failed','interrupted','uncertain')
    AND COALESCE(json_extract(payload_json,'$.deliveryState'),'') IN ('','uncertain')
    AND json_extract(payload_json,'$.deliveryEvidence') IS NULL
  ELSE 0 END;
CREATE INDEX analysis_unread ON session_schedule_results(session_id, CAST(json_extract(result,'$.analysis.turnId') AS TEXT))
WHERE signal='changed' AND json_extract(result,'$.analysis.turnId') IS NOT NULL;

-- +goose Down
DROP INDEX analysis_unread;
DROP INDEX analysis_problem_turn;
