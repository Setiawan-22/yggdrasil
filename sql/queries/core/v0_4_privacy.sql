-- name: GetPIIKeyRingBySubject :one
SELECT *
FROM core.pii_key_rings
WHERE tenant_id = sqlc.arg(tenant_id)
  AND subject_type = sqlc.arg(subject_type)
  AND subject_id = sqlc.arg(subject_id)
  AND deleted_at IS NULL
LIMIT 1;

-- name: CreatePIIKeyRing :one
INSERT INTO core.pii_key_rings (
  id,
  tenant_id,
  subject_type,
  subject_id,
  key_version,
  wrapped_dek_ciphertext,
  dek_nonce
) VALUES (
  sqlc.arg(id),
  sqlc.arg(tenant_id),
  sqlc.arg(subject_type),
  sqlc.arg(subject_id),
  sqlc.arg(key_version),
  sqlc.arg(wrapped_dek_ciphertext),
  sqlc.arg(dek_nonce)
)
RETURNING *;

-- name: ShredPIIKeyRing :one
UPDATE core.pii_key_rings
SET wrapped_dek_ciphertext = '\x'::bytea,
    dek_nonce = '\x'::bytea,
    shredded_at = COALESCE(shredded_at, now())
WHERE tenant_id = sqlc.arg(tenant_id)
  AND subject_type = sqlc.arg(subject_type)
  AND subject_id = sqlc.arg(subject_id)
  AND deleted_at IS NULL
RETURNING *;

-- name: UpsertRetentionPolicy :one
INSERT INTO core.data_retention_policies (
  id,
  tenant_id,
  entity_type,
  retention_days,
  action,
  is_active
) VALUES (
  sqlc.arg(id),
  sqlc.arg(tenant_id),
  sqlc.arg(entity_type),
  sqlc.arg(retention_days),
  sqlc.arg(action),
  sqlc.arg(is_active)
)
ON CONFLICT (tenant_id, entity_type) WHERE deleted_at IS NULL
DO UPDATE SET
  retention_days = EXCLUDED.retention_days,
  action = EXCLUDED.action,
  is_active = EXCLUDED.is_active
RETURNING *;

-- name: ListRetentionPolicies :many
SELECT *
FROM core.data_retention_policies
WHERE tenant_id = sqlc.arg(tenant_id)
  AND deleted_at IS NULL
ORDER BY entity_type ASC;

-- name: CreateErasureRequest :one
INSERT INTO core.erasure_requests (
  id,
  tenant_id,
  subject_type,
  subject_id,
  reason,
  status,
  requested_by
) VALUES (
  sqlc.arg(id),
  sqlc.arg(tenant_id),
  sqlc.arg(subject_type),
  sqlc.arg(subject_id),
  sqlc.arg(reason),
  'pending',
  sqlc.narg(requested_by)
)
RETURNING *;

-- name: GetErasureRequestByID :one
SELECT *
FROM core.erasure_requests
WHERE id = sqlc.arg(id)
  AND deleted_at IS NULL
LIMIT 1;

-- name: ApproveErasureRequest :one
UPDATE core.erasure_requests
SET status = 'approved',
    approved_by = sqlc.arg(approved_by)
WHERE id = sqlc.arg(id)
  AND status = 'pending'
  AND deleted_at IS NULL
RETURNING *;

-- name: MarkErasureRequestProcessing :one
UPDATE core.erasure_requests
SET status = 'processing',
    error_message = NULL
WHERE id = sqlc.arg(id)
  AND status = 'approved'
  AND deleted_at IS NULL
RETURNING *;

-- name: CompleteErasureRequest :one
UPDATE core.erasure_requests
SET status = 'completed',
    completed_at = now(),
    error_message = NULL
WHERE id = sqlc.arg(id)
  AND deleted_at IS NULL
RETURNING *;

-- name: FailErasureRequest :one
UPDATE core.erasure_requests
SET status = 'rejected',
    error_message = sqlc.arg(error_message)
WHERE id = sqlc.arg(id)
  AND deleted_at IS NULL
RETURNING *;

-- name: ListErasureRequests :many
SELECT *
FROM core.erasure_requests
WHERE tenant_id = sqlc.arg(tenant_id)
  AND deleted_at IS NULL
  AND (sqlc.arg(status_filter)::text = '' OR status = sqlc.arg(status_filter)::text)
ORDER BY created_at DESC
LIMIT sqlc.arg(row_limit);
