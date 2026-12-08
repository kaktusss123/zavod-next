-- name: InsertPeerInvite :exec
INSERT INTO peer_invites (id, name, token_hash, expires_at, created_at, consumed_at)
VALUES (?, ?, ?, ?, ?, NULL);

-- name: GetPeerInviteByTokenHash :one
SELECT id, name, token_hash, expires_at, created_at, consumed_at
FROM peer_invites
WHERE token_hash = ?;

-- name: ConsumePeerInviteByID :execrows
UPDATE peer_invites
SET consumed_at = ?
WHERE id = ? AND consumed_at IS NULL;

-- name: InsertPeer :execrows
INSERT INTO peers (peer_id, name, role, credential_hash, last_seen_at, revoked_at)
VALUES (?, ?, ?, ?, ?, ?)
ON CONFLICT(peer_id) DO UPDATE SET
    name = excluded.name,
    role = excluded.role,
    credential_hash = excluded.credential_hash,
    last_seen_at = excluded.last_seen_at,
    revoked_at = excluded.revoked_at
WHERE peers.revoked_at IS NOT NULL;

-- name: GetActivePeerByCredentialHash :one
SELECT peer_id, name, role, credential_hash, last_seen_at, revoked_at
FROM peers
WHERE credential_hash = ? AND revoked_at IS NULL;

-- name: TouchPeerByID :execrows
UPDATE peers
SET last_seen_at = ?
WHERE peer_id = ? AND revoked_at IS NULL;

-- name: ListPeers :many
SELECT peer_id, name, role, credential_hash, last_seen_at, revoked_at
FROM peers
ORDER BY name ASC, peer_id ASC;

-- name: RevokePeerByID :execrows
UPDATE peers
SET revoked_at = ?
WHERE peer_id = ? AND revoked_at IS NULL;

-- name: PeerExists :one
SELECT CAST(
    CASE WHEN EXISTS (SELECT 1 FROM peers WHERE peer_id = ?) THEN 1 ELSE 0 END
AS INTEGER) AS exists_flag;

-- name: InsertAuthSession :exec
INSERT INTO auth_sessions (id, label, token_hash, created_at, last_used_at, revoked_at, exchange_expires_at_ns)
VALUES (?, ?, ?, ?, ?, NULL, ?);

-- name: TouchAuthSessionByTokenHash :one
UPDATE auth_sessions
SET last_used_at = ?
WHERE token_hash = ? AND revoked_at IS NULL AND exchange_expires_at_ns IS NULL
RETURNING id, label, token_hash, created_at, last_used_at, revoked_at, exchange_expires_at_ns;

-- name: RedeemAuthLink :one
UPDATE auth_sessions
SET token_hash = ?,
    exchange_expires_at_ns = NULL,
    last_used_at = ?
WHERE id = ?
  AND token_hash = ?
  AND revoked_at IS NULL
  AND exchange_expires_at_ns IS NOT NULL
  AND exchange_expires_at_ns > ?
RETURNING id, label, token_hash, created_at, last_used_at, revoked_at, exchange_expires_at_ns;

-- name: RevokeAuthSessionByID :execrows
UPDATE auth_sessions
SET revoked_at = ?
WHERE id = ? AND revoked_at IS NULL;

-- name: AuthSessionExists :one
SELECT CAST(
    CASE WHEN EXISTS (SELECT 1 FROM auth_sessions WHERE id = ?) THEN 1 ELSE 0 END
AS INTEGER) AS exists_flag;

-- name: GetPeerCredentialHashByID :one
SELECT credential_hash FROM peers WHERE peer_id = ?;

-- name: RevokePeerInviteByID :execrows
UPDATE peer_invites SET consumed_at = ?
WHERE id = ? AND consumed_at IS NULL;

-- name: PeerInviteExists :one
SELECT count(*) FROM peer_invites WHERE id = ?;
