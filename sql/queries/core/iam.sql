-- name: CreateSession :one
INSERT INTO core.sessions (
  id, user_id, active_tenant_id, active_org_unit_id, token_hash, refresh_token_hash, csrf_token_hash, user_agent, ip_address, last_seen_at, expires_at
) VALUES (
  $1, $2, $3, $4, $5, $6, $7, $8, $9, now(), $10
)
RETURNING *;

-- name: GetSessionByTokenHash :one
SELECT * FROM core.sessions
WHERE token_hash = $1
  AND revoked_at IS NULL
  AND expires_at > now();

-- name: GetSessionByRefreshTokenHash :one
SELECT * FROM core.sessions
WHERE refresh_token_hash = $1
  AND revoked_at IS NULL
  AND expires_at > now();

-- name: TouchSessionLastSeen :exec
UPDATE core.sessions
SET last_seen_at = now()
WHERE id = $1 AND revoked_at IS NULL;

-- name: UpdateSessionTenantBranch :one
UPDATE core.sessions
SET active_tenant_id = $2,
    active_org_unit_id = $3,
    last_seen_at = now()
WHERE id = $1 AND revoked_at IS NULL
RETURNING *;

-- name: RotateSessionTokens :one
UPDATE core.sessions
SET token_hash = $2,
    refresh_token_hash = $3,
    csrf_token_hash = $4,
    last_seen_at = now(),
    expires_at = $5
WHERE id = $1 AND revoked_at IS NULL
RETURNING *;

-- name: RevokeSession :exec
UPDATE core.sessions
SET revoked_at = now()
WHERE id = $1 AND revoked_at IS NULL;

-- name: RevokeSessionsByUserID :exec
UPDATE core.sessions
SET revoked_at = now()
WHERE user_id = $1 AND revoked_at IS NULL;

-- name: CreateCedarPolicy :one
INSERT INTO core.cedar_policies (
  id, tenant_id, policy_id, name, description, cedar_text, is_active, created_by, updated_by
) VALUES (
  $1, $2, $3, $4, $5, $6, $7, $8, $9
)
RETURNING *;

-- name: ListActiveCedarPolicies :many
SELECT * FROM core.cedar_policies
WHERE is_active = true AND deleted_at IS NULL
ORDER BY created_at ASC;

-- name: CreateServiceAccount :one
INSERT INTO core.service_accounts (
  id, tenant_id, name, description, roles, is_active, created_by, updated_by
) VALUES (
  $1, $2, $3, $4, $5, $6, $7, $8
)
RETURNING *;

-- name: CreateAPIKey :one
INSERT INTO core.api_keys (
  id, tenant_id, service_account_id, name, key_prefix, key_hash, scopes, expires_at, created_by
) VALUES (
  $1, $2, $3, $4, $5, $6, $7, $8, $9
)
RETURNING *;

-- name: TouchAPIKeyLastUsed :exec
UPDATE core.api_keys
SET last_used_at = now()
WHERE id = $1;

-- name: UpsertPermission :exec
INSERT INTO core.permissions (
  code, module, resource, action, description
) VALUES (
  $1, $2, $3, $4, $5
)
ON CONFLICT (code) DO UPDATE
SET module = EXCLUDED.module,
    resource = EXCLUDED.resource,
    action = EXCLUDED.action,
    description = EXCLUDED.description;

-- name: CreateRole :one
INSERT INTO core.roles (
  id, tenant_id, code, name, description, is_system, permission_codes, created_by, updated_by
) VALUES (
  $1, $2, $3, $4, $5, $6, $7, $8, $9
)
RETURNING *;

-- name: ListActiveRoles :many
SELECT * FROM core.roles
WHERE deleted_at IS NULL
ORDER BY code ASC;
