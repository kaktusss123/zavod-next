-- +goose Up
ALTER TABLE auth_sessions ADD COLUMN exchange_expires_at_ns INTEGER;

-- +goose Down
ALTER TABLE auth_sessions DROP COLUMN exchange_expires_at_ns;
