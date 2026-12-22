-- +goose Up
CREATE TABLE session_history_chunks (
    session_id         TEXT    NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
    chunk_seq          INTEGER NOT NULL,
    from_seq           INTEGER NOT NULL,
    format_version     INTEGER NOT NULL,
    secret_version     INTEGER NOT NULL DEFAULT 0,
    event_count        INTEGER NOT NULL,
    raw_row_count      INTEGER NOT NULL,
    open_thinking_json TEXT    NOT NULL DEFAULT '{}',
    payload_flate      BLOB    NOT NULL,
    PRIMARY KEY (session_id, chunk_seq)
);

-- +goose Down
DROP TABLE IF EXISTS session_history_chunks;
