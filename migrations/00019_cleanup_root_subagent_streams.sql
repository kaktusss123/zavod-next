-- +goose Up
-- +goose StatementBegin

-- Repair historical Codex sessions where subAgentActivity or collab calls
-- referencing /root created a bogus subagent row with id = sessions.native_session_id.
UPDATE streams
SET parent_stream_id = session_id || ':root'
WHERE role = 'subagent'
  AND EXISTS (
      SELECT 1
      FROM sessions s
      WHERE s.id = streams.session_id
        AND s.native_session_id <> ''
        AND s.native_session_id = streams.parent_stream_id
  );

DELETE FROM dialogs
WHERE EXISTS (
    SELECT 1
    FROM streams st
    JOIN sessions s ON s.id = st.session_id
    WHERE st.id = dialogs.stream_id
      AND st.role = 'subagent'
      AND s.native_session_id <> ''
      AND st.id = s.native_session_id
);

DELETE FROM stream_events
WHERE EXISTS (
    SELECT 1
    FROM streams st
    JOIN sessions s ON s.id = st.session_id
    WHERE st.id = stream_events.stream_id
      AND st.role = 'subagent'
      AND s.native_session_id <> ''
      AND st.id = s.native_session_id
);

DELETE FROM streams
WHERE role = 'subagent'
  AND EXISTS (
      SELECT 1
      FROM sessions s
      WHERE s.id = streams.session_id
        AND s.native_session_id <> ''
        AND s.native_session_id = streams.id
  );

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
SELECT 1;
-- +goose StatementEnd
