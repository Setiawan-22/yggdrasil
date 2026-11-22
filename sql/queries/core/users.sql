-- name: CreateUser :one
INSERT INTO core.users (
  id, email, password_hash, display_name, phone, description, avatar_url, locale, timezone, is_active
) VALUES (
  $1, $2, $3, $4, $5, $6, $7, $8, $9, $10
)
RETURNING *;

-- name: GetUserByID :one
SELECT * FROM core.users
WHERE id = $1 AND deleted_at IS NULL;

-- name: GetUserByEmail :one
SELECT * FROM core.users
WHERE lower(email) = lower($1) AND deleted_at IS NULL;

-- name: UpdateUserLastLogin :exec
UPDATE core.users
SET last_login_at = now()
WHERE id = $1 AND deleted_at IS NULL;

-- name: UpdateUserPasswordHash :one
UPDATE core.users
SET password_hash = $2
WHERE id = $1 AND version = $3 AND deleted_at IS NULL
RETURNING *;
