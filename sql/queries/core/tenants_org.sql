-- name: CreateTenant :one
INSERT INTO core.tenants (
  id, slug, name, status, theme_tokens, created_by, updated_by
) VALUES (
  $1, $2, $3, $4, $5, $6, $7
)
RETURNING *;

-- name: GetTenantByID :one
SELECT * FROM core.tenants
WHERE id = $1 AND deleted_at IS NULL;

-- name: GetTenantBySlug :one
SELECT * FROM core.tenants
WHERE lower(slug) = lower($1) AND deleted_at IS NULL;

-- name: CreateOrgUnit :one
INSERT INTO core.org_units (
  id, tenant_id, parent_id, kind, code, name, description, created_by, updated_by
) VALUES (
  $1, $2, $3, $4, $5, $6, $7, $8, $9
)
RETURNING *;

-- name: GetOrgUnitByID :one
SELECT * FROM core.org_units
WHERE id = $1 AND deleted_at IS NULL;

-- name: ListOrgUnits :many
SELECT * FROM core.org_units
WHERE deleted_at IS NULL
ORDER BY path ASC;

-- name: UpdateOrgUnitParent :one
UPDATE core.org_units
SET parent_id = $3,
    updated_by = $4
WHERE id = $1 AND version = $2 AND deleted_at IS NULL
RETURNING *;

-- name: CreateTenantMembership :one
INSERT INTO core.tenant_memberships (
  id, tenant_id, user_id, default_org_unit_id, job_title, description, roles, status, created_by, updated_by
) VALUES (
  $1, $2, $3, $4, $5, $6, $7, $8, $9, $10
)
RETURNING *;

-- name: GetTenantMembershipByID :one
SELECT * FROM core.tenant_memberships
WHERE id = $1 AND deleted_at IS NULL;

-- name: GetTenantMembershipByUserID :one
SELECT * FROM core.tenant_memberships
WHERE user_id = $1 AND deleted_at IS NULL;

-- name: ListTenantMemberships :many
SELECT * FROM core.tenant_memberships
WHERE deleted_at IS NULL
ORDER BY created_at ASC;

-- name: UpdateTenantMembershipRoles :one
UPDATE core.tenant_memberships
SET roles = $3,
    updated_by = $4
WHERE id = $1 AND version = $2 AND deleted_at IS NULL
RETURNING *;

-- name: CreateGroup :one
INSERT INTO core.groups (
  id, tenant_id, org_unit_id, code, name, description, roles, created_by, updated_by
) VALUES (
  $1, $2, $3, $4, $5, $6, $7, $8, $9
)
RETURNING *;

-- name: CreateGroupMember :one
INSERT INTO core.group_members (
  id, tenant_id, group_id, membership_id, role_in_group, created_by, updated_by
) VALUES (
  $1, $2, $3, $4, $5, $6, $7
)
RETURNING *;
