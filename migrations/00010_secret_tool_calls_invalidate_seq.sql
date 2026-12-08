-- +goose Up
-- +goose StatementBegin

ALTER TABLE secret_tool_calls
    ADD COLUMN invalidate_through_seq INTEGER NOT NULL DEFAULT 0;

UPDATE secret_tool_calls
SET invalidate_through_seq = COALESCE((SELECT last_seq FROM node_meta WHERE id = 1), 0);

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

ALTER TABLE secret_tool_calls
    DROP COLUMN invalidate_through_seq;

-- +goose StatementEnd
