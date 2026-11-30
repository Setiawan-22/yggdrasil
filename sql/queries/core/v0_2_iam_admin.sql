-- Sessions & Impersonation (K9)
-- name: CreateImpersonationSession :one
INSERT INTO core.sessions (
  id,
  user_id,
  active_tenant_id,
  active_org_unit_id,
  token_hash,
  refresh_token_hash,
  csrf_token_hash,
  user_agent,
  ip_address,
  last_seen_at,
  expires_at,
  impersonated_by_user_id,
  impersonation_reason,
  impersonation_expires_at
) VALUES (
  $1, $2, $3, $4, $5, $6, $7, $8, $9, now(), $10, $11, $12, $13
)
RETURNING *;

-- name: GetSessionByID :one
SELECT * FROM core.sessions
WHERE id = $1;

-- name: ListActiveSessionsByUser :many
SELECT
  s.*,
  u.email AS user_email,
  u.display_name AS user_display_name,
  COALESCE(actor.email, '') AS impersonated_by_email
FROM core.sessions s
JOIN core.users u ON u.id = s.user_id
LEFT JOIN core.users actor ON actor.id = s.impersonated_by_user_id
WHERE s.user_id = $1
  AND s.revoked_at IS NULL
  AND s.expires_at > now()
ORDER BY s.last_seen_at DESC NULLS LAST, s.created_at DESC
LIMIT $2;

-- name: ListActiveSessionsByTenant :many
SELECT
  s.*,
  u.email AS user_email,
  u.display_name AS user_display_name,
  COALESCE(actor.email, '') AS impersonated_by_email
FROM core.sessions s
JOIN core.users u ON u.id = s.user_id
LEFT JOIN core.users actor ON actor.id = s.impersonated_by_user_id
WHERE s.active_tenant_id = $1
  AND s.revoked_at IS NULL
  AND s.expires_at > now()
ORDER BY s.last_seen_at DESC NULLS LAST, s.created_at DESC
LIMIT $2;

-- Admin Users, Memberships & OrgUnits (T1)
-- name: ListTenantMembersDetailed :many
SELECT
  tm.id,
  tm.tenant_id,
  tm.user_id,
  tm.default_org_unit_id,
  tm.job_title,
  tm.description,
  tm.roles,
  tm.status,
  tm.version,
  tm.created_at,
  tm.updated_at,
  u.email,
  u.display_name,
  u.is_active AS user_active,
  u.locale,
  u.timezone,
  COALESCE(ou.code, '') AS org_unit_code,
  COALESCE(ou.name, '') AS org_unit_name
FROM core.tenant_memberships tm
JOIN core.users u ON u.id = tm.user_id
LEFT JOIN core.org_units ou
  ON ou.tenant_id = tm.tenant_id
 AND ou.id = tm.default_org_unit_id
 AND ou.deleted_at IS NULL
WHERE tm.deleted_at IS NULL
  AND u.deleted_at IS NULL
  AND (sqlc.narg('org_unit_id')::uuid IS NULL OR tm.default_org_unit_id = sqlc.narg('org_unit_id')::uuid)
  AND (sqlc.narg('status')::text IS NULL OR tm.status = sqlc.narg('status')::text)
  AND (
    sqlc.narg('search')::text IS NULL
    OR lower(u.email) LIKE '%' || lower(sqlc.narg('search')::text) || '%'
    OR lower(u.display_name) LIKE '%' || lower(sqlc.narg('search')::text) || '%'
  )
ORDER BY u.display_name ASC, u.email ASC
LIMIT $1;

-- name: GetTenantMemberDetailed :one
SELECT
  tm.id,
  tm.tenant_id,
  tm.user_id,
  tm.default_org_unit_id,
  tm.job_title,
  tm.description,
  tm.roles,
  tm.status,
  tm.version,
  tm.created_at,
  tm.updated_at,
  u.email,
  u.display_name,
  u.is_active AS user_active,
  u.locale,
  u.timezone,
  COALESCE(ou.code, '') AS org_unit_code,
  COALESCE(ou.name, '') AS org_unit_name
FROM core.tenant_memberships tm
JOIN core.users u ON u.id = tm.user_id
LEFT JOIN core.org_units ou
  ON ou.tenant_id = tm.tenant_id
 AND ou.id = tm.default_org_unit_id
 AND ou.deleted_at IS NULL
WHERE tm.id = $1
  AND tm.deleted_at IS NULL
  AND u.deleted_at IS NULL;

-- name: UpdateTenantMembershipAdmin :one
UPDATE core.tenant_memberships
SET default_org_unit_id = $3,
    job_title = $4,
    roles = $5,
    status = $6,
    updated_by = $7
WHERE id = $1
  AND version = $2
  AND deleted_at IS NULL
RETURNING *;

-- Roles, Permissions & Access Policies (T1)
-- name: ListPermissionsCatalog :many
SELECT * FROM core.permissions
ORDER BY module ASC, resource ASC, action ASC;

-- name: UpsertTenantRole :one
INSERT INTO core.roles (
  id,
  tenant_id,
  code,
  name,
  description,
  is_system,
  permission_codes,
  branch_scope,
  created_by,
  updated_by
) VALUES (
  $1, $2, $3, $4, $5, $6, $7, $8, $9, $10
)
ON CONFLICT (tenant_id, code) WHERE deleted_at IS NULL
DO UPDATE SET
  name = EXCLUDED.name,
  description = EXCLUDED.description,
  permission_codes = EXCLUDED.permission_codes,
  branch_scope = EXCLUDED.branch_scope,
  updated_by = EXCLUDED.updated_by
RETURNING *;

-- name: UpsertTenantAccessPolicy :one
INSERT INTO core.cedar_policies (
  id,
  tenant_id,
  policy_id,
  name,
  description,
  cedar_text,
  is_active,
  created_by,
  updated_by
) VALUES (
  $1, $2, $3, $4, $5, $6, $7, $8, $9
)
ON CONFLICT (tenant_id, policy_id) WHERE deleted_at IS NULL
DO UPDATE SET
  name = EXCLUDED.name,
  description = EXCLUDED.description,
  cedar_text = EXCLUDED.cedar_text,
  is_active = EXCLUDED.is_active,
  updated_by = EXCLUDED.updated_by
RETURNING *;

-- Audit Logs Viewer (K9 / T1)
-- name: ListAuditLogsFiltered :many
SELECT
  a.seq,
  a.id,
  a.tenant_id,
  a.user_id,
  a.actor_user_id,
  a.principal_type,
  a.trace_id,
  a.schema_name,
  a.table_name,
  a.record_id,
  a.action,
  a.old_data,
  a.new_data,
  a.created_at,
  COALESCE(u.email, '') AS user_email,
  COALESCE(u.display_name, '') AS user_display_name,
  COALESCE(actor.email, '') AS actor_email,
  COALESCE(actor.display_name, '') AS actor_display_name
FROM core.audit_logs a
LEFT JOIN core.users u ON u.id = a.user_id
LEFT JOIN core.users actor ON actor.id = a.actor_user_id
WHERE (sqlc.narg('table_name')::text IS NULL OR a.table_name = sqlc.narg('table_name')::text)
  AND (sqlc.narg('action')::text IS NULL OR a.action = sqlc.narg('action')::text)
  AND (sqlc.narg('trace_id')::text IS NULL OR a.trace_id = sqlc.narg('trace_id')::text)
  AND (sqlc.narg('user_id')::uuid IS NULL OR a.user_id = sqlc.narg('user_id')::uuid)
  AND (sqlc.narg('actor_user_id')::uuid IS NULL OR a.actor_user_id = sqlc.narg('actor_user_id')::uuid)
  AND (sqlc.arg('impersonated_only')::boolean = false OR a.actor_user_id IS NOT NULL)
  AND (sqlc.narg('before_seq')::bigint IS NULL OR a.seq < sqlc.narg('before_seq')::bigint)
ORDER BY a.seq DESC
LIMIT $1;

-- River Job Queue Monitor (T1 — strictly tenant-scoped via args->>'tenant_id')
-- name: ListTenantRiverJobs :many
SELECT
  id,
  state::text AS state,
  attempt,
  max_attempts,
  attempted_at,
  created_at,
  finalized_at,
  scheduled_at,
  priority,
  args::text AS args_json,
  kind,
  queue,
  COALESCE(errors[array_length(errors, 1)]->>'error', '')::text AS last_error
FROM core.river_job
WHERE args->>'tenant_id' = sqlc.arg('tenant_id')::text
  AND (sqlc.narg('state')::text IS NULL OR state::text = sqlc.narg('state')::text)
  AND (sqlc.narg('queue')::text IS NULL OR queue = sqlc.narg('queue')::text)
ORDER BY id DESC
LIMIT $1;

-- name: CountTenantRiverJobsByState :many
SELECT
  state::text AS state,
  COUNT(*)::bigint AS total
FROM core.river_job
WHERE args->>'tenant_id' = sqlc.arg('tenant_id')::text
GROUP BY state;

-- name: RetryTenantRiverJob :one
UPDATE core.river_job
SET state = 'available'::core.river_job_state,
    scheduled_at = now(),
    finalized_at = NULL,
    max_attempts = GREATEST(max_attempts, attempt + 1)
WHERE id = $1
  AND args->>'tenant_id' = sqlc.arg('tenant_id')::text
  AND state IN ('retryable', 'discarded', 'cancelled', 'scheduled')
RETURNING
  id,
  state::text AS state,
  attempt,
  max_attempts,
  attempted_at,
  created_at,
  finalized_at,
  scheduled_at,
  priority,
  args::text AS args_json,
  kind,
  queue,
  COALESCE(errors[array_length(errors, 1)]->>'error', '')::text AS last_error;

-- name: CancelTenantRiverJob :one
UPDATE core.river_job
SET state = 'cancelled'::core.river_job_state,
    finalized_at = now()
WHERE id = $1
  AND args->>'tenant_id' = sqlc.arg('tenant_id')::text
  AND state IN ('available', 'pending', 'retryable', 'scheduled')
RETURNING
  id,
  state::text AS state,
  attempt,
  max_attempts,
  attempted_at,
  created_at,
  finalized_at,
  scheduled_at,
  priority,
  args::text AS args_json,
  kind,
  queue,
  COALESCE(errors[array_length(errors, 1)]->>'error', '')::text AS last_error;
