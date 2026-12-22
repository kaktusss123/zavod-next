-- name: GetNodeMeta :one
SELECT node_id, node_epoch, last_seq, created_at
FROM node_meta
WHERE id = 1;

-- name: InitNodeMeta :exec
INSERT OR IGNORE INTO node_meta (id, node_id, node_epoch, last_seq, created_at)
VALUES (1, ?, ?, 0, ?);

-- name: IncrementLastSeq :one
UPDATE node_meta
SET last_seq = last_seq + 1
WHERE id = 1
RETURNING last_seq;

-- name: GetMaxStreamEventSeq :one
SELECT CAST(MAX(
    COALESCE((SELECT MAX(seq) FROM stream_events), 0),
    COALESCE((SELECT MAX(compacted_through_seq) FROM sessions), 0)
) AS INTEGER) AS max_seq;
