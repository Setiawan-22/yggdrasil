-- v0.3 Batch 1: Tenant Lifecycle (K5), Metering & Quotas (K8), Service Accounts/API Keys & Webhooks (#14)

-- Tenant Lifecycle
-- name: GetTenantStatusByID :one
SELECT
  id,
  slug,
  name,
  status,
  suspended_at,
  suspension_reason,
  purge_scheduled_at,
  version,
  deleted_at
FROM core.tenants
WHERE id = $1;

-- name: UpdateTenantSuspended :one
UPDATE core.tenants
SET status = 'suspended',
    suspended_at = now(),
    suspension_reason = sqlc.narg('suspension_reason')::text,
    updated_by = sqlc.narg('updated_by')::uuid
WHERE id = $1 AND deleted_at IS NULL
RETURNING *;

-- name: UpdateTenantResumed :one
UPDATE core.tenants
SET status = 'active',
    suspended_at = NULL,
    suspension_reason = NULL,
    updated_by = sqlc.narg('updated_by')::uuid
WHERE id = $1 AND deleted_at IS NULL
RETURNING *;

-- name: ScheduleTenantPurge :one
UPDATE core.tenants
SET purge_scheduled_at = $2,
    deleted_at = now(),
    updated_by = sqlc.narg('updated_by')::uuid
WHERE id = $1
  AND status = 'suspended'
  AND deleted_at IS NULL
RETURNING *;

-- Tenant Quotas (K8)
-- name: UpsertTenantQuota :one
INSERT INTO core.tenant_quotas (
  id,
  tenant_id,
  metric_key,
  soft_limit,
  hard_limit,
  period,
  created_by,
  updated_by
) VALUES (
  $1, $2, $3, $4, $5, $6, $7, $8
)
ON CONFLICT (tenant_id, metric_key) WHERE deleted_at IS NULL
DO UPDATE SET
  soft_limit = EXCLUDED.soft_limit,
  hard_limit = EXCLUDED.hard_limit,
  period = EXCLUDED.period,
  updated_by = EXCLUDED.updated_by
RETURNING *;

-- name: GetTenantQuotaByMetric :one
SELECT * FROM core.tenant_quotas
WHERE metric_key = $1 AND deleted_at IS NULL;

-- name: ListTenantQuotas :many
SELECT * FROM core.tenant_quotas
WHERE deleted_at IS NULL
ORDER BY metric_key ASC;

-- Tenant Usage Metrics (K8)
-- name: IncrementTenantUsageMetric :one
INSERT INTO core.tenant_usage_metrics (
  id,
  tenant_id,
  metric_key,
  period_key,
  current_value
) VALUES (
  $1, $2, $3, $4, $5
)
ON CONFLICT (tenant_id, metric_key, period_key)
DO UPDATE SET
  current_value = core.tenant_usage_metrics.current_value + EXCLUDED.current_value,
  updated_at = now()
RETURNING *;

-- name: SetTenantUsageMetric :one
INSERT INTO core.tenant_usage_metrics (
  id,
  tenant_id,
  metric_key,
  period_key,
  current_value
) VALUES (
  $1, $2, $3, $4, $5
)
ON CONFLICT (tenant_id, metric_key, period_key)
DO UPDATE SET
  current_value = EXCLUDED.current_value,
  updated_at = now()
RETURNING *;

-- name: GetTenantUsageMetric :one
SELECT * FROM core.tenant_usage_metrics
WHERE metric_key = $1 AND period_key = $2 AND deleted_at IS NULL;

-- name: ListTenantUsageMetricsByPeriod :many
SELECT * FROM core.tenant_usage_metrics
WHERE (sqlc.narg('period_key')::text IS NULL OR period_key = sqlc.narg('period_key')::text OR period_key = 'total')
  AND deleted_at IS NULL
ORDER BY metric_key ASC, period_key DESC;

-- Service Accounts & API Keys (#14)
-- name: GetServiceAccountByID :one
SELECT * FROM core.service_accounts
WHERE id = $1 AND deleted_at IS NULL;

-- name: ListServiceAccounts :many
SELECT * FROM core.service_accounts
WHERE deleted_at IS NULL
ORDER BY created_at DESC;

-- name: ListAPIKeys :many
SELECT
  ak.id,
  ak.tenant_id,
  ak.service_account_id,
  ak.name,
  ak.key_prefix,
  ak.scopes,
  ak.expires_at,
  ak.last_used_at,
  ak.revoked_at,
  ak.created_at,
  ak.created_by,
  sa.name AS service_account_name,
  sa.roles AS service_account_roles
FROM core.api_keys ak
JOIN core.service_accounts sa
  ON sa.tenant_id = ak.tenant_id
 AND sa.id = ak.service_account_id
WHERE (sqlc.narg('service_account_id')::uuid IS NULL OR ak.service_account_id = sqlc.narg('service_account_id')::uuid)
  AND sa.deleted_at IS NULL
ORDER BY ak.created_at DESC;

-- name: GetAPIKeyByID :one
SELECT
  ak.id,
  ak.tenant_id,
  ak.service_account_id,
  ak.name,
  ak.key_prefix,
  ak.scopes,
  ak.expires_at,
  ak.last_used_at,
  ak.revoked_at,
  ak.created_at,
  ak.created_by
FROM core.api_keys ak
WHERE ak.id = $1;

-- name: RevokeAPIKey :one
UPDATE core.api_keys
SET revoked_at = now()
WHERE id = $1 AND revoked_at IS NULL
RETURNING
  id,
  tenant_id,
  service_account_id,
  name,
  key_prefix,
  scopes,
  expires_at,
  last_used_at,
  revoked_at,
  created_at,
  created_by;

-- Webhook Endpoints & Deliveries (#14)
-- name: CreateWebhookEndpoint :one
INSERT INTO core.webhook_endpoints (
  id,
  tenant_id,
  name,
  target_url,
  event_topics,
  signing_secret_id,
  is_active,
  timeout_ms,
  max_retries,
  created_by,
  updated_by
) VALUES (
  $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11
)
RETURNING *;

-- name: UpdateWebhookEndpoint :one
UPDATE core.webhook_endpoints
SET name = $3,
    target_url = $4,
    event_topics = $5,
    is_active = $6,
    timeout_ms = $7,
    max_retries = $8,
    updated_by = $9
WHERE id = $1 AND version = $2 AND deleted_at IS NULL
RETURNING *;

-- name: GetWebhookEndpointByID :one
SELECT * FROM core.webhook_endpoints
WHERE id = $1 AND deleted_at IS NULL;

-- name: ListWebhookEndpoints :many
SELECT * FROM core.webhook_endpoints
WHERE deleted_at IS NULL
ORDER BY created_at DESC;

-- name: ListActiveWebhookEndpoints :many
SELECT * FROM core.webhook_endpoints
WHERE is_active = true AND deleted_at IS NULL
ORDER BY created_at ASC;

-- name: SoftDeleteWebhookEndpoint :one
UPDATE core.webhook_endpoints
SET is_active = false,
    deleted_at = now(),
    updated_by = sqlc.narg('updated_by')::uuid
WHERE id = $1 AND deleted_at IS NULL
RETURNING *;

-- name: CreateWebhookDelivery :one
INSERT INTO core.webhook_deliveries (
  id,
  tenant_id,
  endpoint_id,
  event_topic,
  idempotency_key,
  payload_json,
  status,
  attempt_count,
  next_attempt_at,
  trace_id
) VALUES (
  $1, $2, $3, $4, $5, $6, $7, 0, $8, $9
)
ON CONFLICT (tenant_id, endpoint_id, idempotency_key)
DO UPDATE SET updated_at = core.webhook_deliveries.updated_at
RETURNING *;

-- name: GetWebhookDeliveryByID :one
SELECT * FROM core.webhook_deliveries
WHERE id = $1 AND deleted_at IS NULL;

-- name: ListWebhookDeliveries :many
SELECT * FROM core.webhook_deliveries
WHERE deleted_at IS NULL
  AND (sqlc.narg('endpoint_id')::uuid IS NULL OR endpoint_id = sqlc.narg('endpoint_id')::uuid)
  AND (sqlc.narg('status')::text IS NULL OR status = sqlc.narg('status')::text)
ORDER BY created_at DESC
LIMIT $1;

-- name: UpdateWebhookDeliveryAttempt :one
UPDATE core.webhook_deliveries
SET status = $2,
    attempt_count = $3,
    last_http_status = $4,
    last_error = $5,
    next_attempt_at = $6
WHERE id = $1 AND deleted_at IS NULL
RETURNING *;

-- name: MarkWebhookDeliveryDelivered :one
UPDATE core.webhook_deliveries
SET status = 'delivered',
    attempt_count = $2,
    last_http_status = $3,
    last_error = NULL,
    next_attempt_at = NULL,
    delivered_at = now()
WHERE id = $1 AND deleted_at IS NULL
RETURNING *;

-- name: MarkWebhookDeliveryDeadLetter :one
UPDATE core.webhook_deliveries
SET status = 'dead_letter',
    attempt_count = $2,
    last_http_status = $3,
    last_error = $4,
    next_attempt_at = NULL
WHERE id = $1 AND deleted_at IS NULL
RETURNING *;

-- name: ResetWebhookDeliveryForReplay :one
UPDATE core.webhook_deliveries
SET status = 'pending',
    attempt_count = 0,
    last_error = NULL,
    next_attempt_at = now(),
    delivered_at = NULL
WHERE id = $1 AND deleted_at IS NULL
RETURNING *;
