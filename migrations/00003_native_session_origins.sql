-- +goose Up
CREATE TABLE native_session_origins (
    session_id        TEXT PRIMARY KEY REFERENCES sessions(id) ON DELETE CASCADE,
    native_session_id TEXT NOT NULL
);

-- +goose Down
DROP TABLE native_session_origins;
