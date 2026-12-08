-- +goose Up
ALTER TABLE session_projects ADD COLUMN binding_id TEXT NOT NULL DEFAULT '';
UPDATE session_projects SET binding_id = lower(hex(randomblob(16)));
CREATE UNIQUE INDEX idx_session_project_binding ON session_projects(binding_id) WHERE binding_id <> '';

-- +goose StatementBegin
CREATE TRIGGER legacy_session_project_binding
AFTER INSERT ON session_projects
WHEN NEW.binding_id = ''
BEGIN
    UPDATE session_projects SET binding_id = lower(hex(randomblob(16)))
    WHERE session_id = NEW.session_id AND name = NEW.name;
END;
-- +goose StatementEnd

-- +goose Down
DROP TRIGGER legacy_session_project_binding;
DROP INDEX idx_session_project_binding;
ALTER TABLE session_projects DROP COLUMN binding_id;
