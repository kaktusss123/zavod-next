-- +goose Up
CREATE TABLE command_intake (
    command_id TEXT PRIMARY KEY NOT NULL,
    node_id TEXT NOT NULL,
    node_epoch TEXT NOT NULL,
    operation TEXT NOT NULL,
    session_id TEXT NOT NULL,
    fingerprint TEXT NOT NULL,
    state TEXT NOT NULL,
    result_id TEXT NOT NULL,
    attempt_id TEXT NOT NULL,
    delivery_state TEXT NOT NULL,
    seq INTEGER NOT NULL,
    target_deleted INTEGER NOT NULL DEFAULT 0,
    reason TEXT NOT NULL,
    write_possible INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL
);
CREATE INDEX idx_command_intake_session ON command_intake(session_id);
CREATE UNIQUE INDEX idx_command_intake_attempt ON command_intake(attempt_id) WHERE attempt_id <> '';

-- Retain the identity of old receipts only. Their result payload can contain user input.
CREATE TABLE deleted_command_keys (
    command_id TEXT NOT NULL,
    operation TEXT NOT NULL,
    target_id TEXT NOT NULL,
    PRIMARY KEY (command_id, operation, target_id)
);

-- +goose Down
DROP TABLE deleted_command_keys;
DROP TABLE command_intake;
