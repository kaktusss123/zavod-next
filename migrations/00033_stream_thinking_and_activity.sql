-- +goose Up
-- +goose StatementBegin
ALTER TABLE streams ADD COLUMN thinking_level TEXT NOT NULL DEFAULT '';
ALTER TABLE streams ADD COLUMN active_activity_json TEXT NOT NULL DEFAULT '';
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE streams DROP COLUMN active_activity_json;
ALTER TABLE streams DROP COLUMN thinking_level;
-- +goose StatementEnd
