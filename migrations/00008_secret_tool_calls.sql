-- +goose Up
-- +goose StatementBegin

CREATE TABLE secret_tool_calls (
    session_id   TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
    stream_id    TEXT NOT NULL,
    turn_id      TEXT NOT NULL,
    tool_call_id TEXT NOT NULL,
    PRIMARY KEY (session_id, stream_id, turn_id, tool_call_id)
);

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DROP TABLE IF EXISTS secret_tool_calls;

-- +goose StatementEnd
