-- name: InsertSessionProject :exec
INSERT INTO session_projects (
    session_id, name, canonical_path, kind, agent_kit_task_ref, added_at
) VALUES (
    ?, ?, ?, ?, ?, ?
);

-- name: DeleteSessionProject :execrows
DELETE FROM session_projects
WHERE session_id = ? AND name = ?;

-- name: ListSessionProjects :many
SELECT name, canonical_path, kind, agent_kit_task_ref, added_at, binding_id
FROM session_projects
WHERE session_id = ?
ORDER BY added_at ASC, name ASC;

-- name: ListProjectPaths :many
SELECT DISTINCT sp.canonical_path
FROM session_projects sp
JOIN sessions s ON s.id = sp.session_id
WHERE s.deleted_at IS NULL
  AND sp.canonical_path <> ''
  AND (CAST(sqlc.arg(include_analysis) AS INTEGER) OR NOT EXISTS (
    SELECT 1 FROM session_schedule_access a WHERE a.session_id = sp.session_id AND a.analysis <> ''
  ))
ORDER BY sp.canonical_path ASC;

-- name: GetProjectBindingID :one
SELECT binding_id FROM session_projects WHERE session_id = ? AND name = ?;

-- name: GetProjectNameByBinding :one
SELECT name FROM session_projects WHERE session_id = ? AND binding_id = ?;
