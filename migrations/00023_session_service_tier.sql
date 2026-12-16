-- +goose Up
ALTER TABLE sessions ADD COLUMN service_tier TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE sessions DROP COLUMN service_tier;
