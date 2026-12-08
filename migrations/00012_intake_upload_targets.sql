-- +goose Up
CREATE UNIQUE INDEX idx_command_upload_target
ON command_intake (session_id, result_id) WHERE operation = 'upload_attachment';

-- +goose Down
DROP INDEX idx_command_upload_target;
