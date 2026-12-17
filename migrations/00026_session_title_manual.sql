-- +goose Up
ALTER TABLE sessions ADD COLUMN title_manual INTEGER NOT NULL DEFAULT 1;

-- +goose Down
ALTER TABLE sessions DROP COLUMN title_manual;
