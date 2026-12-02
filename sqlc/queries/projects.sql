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
SELECT name, canonical_path, kind, agent_kit_task_ref, added_at
FROM session_projects
WHERE session_id = ?
ORDER BY added_at ASC, name ASC;
