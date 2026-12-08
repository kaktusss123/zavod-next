-- +goose Up
ALTER TABLE sessions ADD COLUMN intake_fence INTEGER NOT NULL DEFAULT 0;
ALTER TABLE command_intake ADD COLUMN fence INTEGER NOT NULL DEFAULT 0;
CREATE INDEX idx_command_intake_pending
ON command_intake (created_at, command_id) WHERE state = 'accepted';

-- +goose Down
DROP INDEX idx_command_intake_pending;
ALTER TABLE command_intake DROP COLUMN fence;
ALTER TABLE sessions DROP COLUMN intake_fence;
