-- +goose Up
CREATE TABLE deleted_create_commands (
    command_id TEXT PRIMARY KEY NOT NULL,
    body_hash  TEXT NOT NULL
);

-- +goose Down
DROP TABLE deleted_create_commands;
