-- name: CreateRefreshToken :one
INSERT INTO refresh_tokens (user_id, token_hash, family_id, parent_id, expires_at)
VALUES ($1, $2, $3, $4, $5)
RETURNING id, user_id, token_hash, family_id, parent_id, rotated_at, revoked_at, expires_at, created_at;

-- name: GetRefreshTokenByHashForUpdate :one
SELECT id, user_id, token_hash, family_id, parent_id, rotated_at, revoked_at, expires_at, created_at
FROM refresh_tokens
WHERE token_hash = $1
FOR UPDATE;

-- name: RotateRefreshToken :exec
UPDATE refresh_tokens
SET rotated_at = now()
WHERE id = $1;

-- name: RevokeTokenFamily :exec
UPDATE refresh_tokens
SET revoked_at = now()
WHERE family_id = $1 AND revoked_at IS NULL;

-- name: RevokeTokenFamilyByHash :exec
UPDATE refresh_tokens
SET revoked_at = now()
WHERE family_id = (SELECT rt.family_id FROM refresh_tokens rt WHERE rt.token_hash = $1)
  AND revoked_at IS NULL;
