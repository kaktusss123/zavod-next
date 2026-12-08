-- name: InsertSecretFile :exec
INSERT INTO secret_files (
    id, session_id, name, source_kind, source_ref,
    storage_name, size_bytes, keep_until_deleted, created_at, expires_at
) VALUES (
    ?, ?, ?, ?, ?,
    ?, ?, ?, ?, ?
);

-- name: GetSecretFile :one
SELECT id, session_id, name, source_kind, source_ref,
       storage_name, size_bytes, keep_until_deleted, created_at, expires_at
FROM secret_files
WHERE id = ? AND session_id = ?;

-- name: GetSecretFileBySource :one
SELECT id, session_id, name, source_kind, source_ref,
       storage_name, size_bytes, keep_until_deleted, created_at, expires_at
FROM secret_files
WHERE session_id = ? AND source_kind = ? AND source_ref = ?
LIMIT 1;

-- name: ListSessionSecretFiles :many
SELECT id, session_id, name, source_kind, source_ref,
       storage_name, size_bytes, keep_until_deleted, created_at, expires_at
FROM secret_files
WHERE session_id = ?
ORDER BY created_at DESC, id DESC;

-- name: UpdateSecretFileRetention :execrows
UPDATE secret_files
SET keep_until_deleted = ?, expires_at = ?
WHERE id = ? AND session_id = ?;

-- name: DeleteSecretFile :execrows
DELETE FROM secret_files
WHERE id = ? AND session_id = ?;

-- name: ListExpiredSecretFiles :many
SELECT id, session_id, storage_name, expires_at
FROM secret_files
WHERE keep_until_deleted = 0 AND expires_at IS NOT NULL;

-- name: DeleteSecretFileByID :execrows
DELETE FROM secret_files
WHERE id = ?;

-- name: ListAllSecretStorageNames :many
SELECT storage_name
FROM secret_files;

-- name: ListSessionSecretStorageNames :many
SELECT storage_name
FROM secret_files
WHERE session_id = ?;
