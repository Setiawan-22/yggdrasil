-- Dynamic Config (#11)
-- name: UpsertDynamicConfig :one
INSERT INTO core.dynamic_configs (
  id,
  tenant_id,
  org_unit_id,
  config_key,
  value_type,
  value_json,
  is_feature_flag,
  description,
  created_by,
  updated_by
) VALUES (
  $1, $2, $3, $4, $5, $6, $7, $8, $9, $10
)
ON CONFLICT (tenant_id, org_unit_id, config_key) WHERE deleted_at IS NULL
DO UPDATE SET
  value_type = EXCLUDED.value_type,
  value_json = EXCLUDED.value_json,
  is_feature_flag = EXCLUDED.is_feature_flag,
  description = EXCLUDED.description,
  updated_by = EXCLUDED.updated_by
RETURNING *;

-- name: GetDynamicConfigByScope :one
SELECT * FROM core.dynamic_configs
WHERE config_key = $1
  AND deleted_at IS NULL
  AND tenant_id IS NOT DISTINCT FROM sqlc.narg('tenant_id')::uuid
  AND org_unit_id IS NOT DISTINCT FROM sqlc.narg('org_unit_id')::uuid;

-- name: ListDynamicConfigCandidates :many
SELECT * FROM core.dynamic_configs
WHERE config_key = $1
  AND deleted_at IS NULL
  AND (
    tenant_id IS NULL
    OR (
      tenant_id = sqlc.narg('tenant_id')::uuid
      AND (
        org_unit_id IS NULL
        OR org_unit_id = sqlc.narg('org_unit_id')::uuid
      )
    )
  )
ORDER BY
  CASE
    WHEN tenant_id IS NOT NULL AND org_unit_id IS NOT NULL THEN 1
    WHEN tenant_id IS NOT NULL AND org_unit_id IS NULL THEN 2
    ELSE 3
  END ASC;

-- name: ListDynamicConfigs :many
SELECT * FROM core.dynamic_configs
WHERE deleted_at IS NULL
  AND (
    sqlc.narg('tenant_id')::uuid IS NULL
    OR tenant_id IS NULL
    OR tenant_id = sqlc.narg('tenant_id')::uuid
  )
ORDER BY config_key ASC, tenant_id NULLS FIRST, org_unit_id NULLS FIRST;

-- name: SoftDeleteDynamicConfig :one
UPDATE core.dynamic_configs
SET deleted_at = now(),
    updated_by = sqlc.narg('updated_by')::uuid
WHERE config_key = $1
  AND deleted_at IS NULL
  AND tenant_id IS NOT DISTINCT FROM sqlc.narg('tenant_id')::uuid
  AND org_unit_id IS NOT DISTINCT FROM sqlc.narg('org_unit_id')::uuid
RETURNING *;

-- Secret Vault (#11)
-- name: UpsertVaultSecret :one
INSERT INTO core.vault_secrets (
  id,
  tenant_id,
  secret_key,
  ciphertext,
  nonce,
  encrypted_dek,
  dek_nonce,
  kek_version,
  description,
  created_by,
  updated_by
) VALUES (
  $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11
)
ON CONFLICT (tenant_id, secret_key) WHERE deleted_at IS NULL
DO UPDATE SET
  ciphertext = EXCLUDED.ciphertext,
  nonce = EXCLUDED.nonce,
  encrypted_dek = EXCLUDED.encrypted_dek,
  dek_nonce = EXCLUDED.dek_nonce,
  kek_version = EXCLUDED.kek_version,
  description = EXCLUDED.description,
  updated_by = EXCLUDED.updated_by
RETURNING *;

-- name: GetVaultSecretByKey :one
SELECT * FROM core.vault_secrets
WHERE secret_key = $1
  AND deleted_at IS NULL;

-- name: ListVaultSecretMetadata :many
-- Excludes cryptographic material (ciphertext, nonce, encrypted_dek, dek_nonce).
SELECT
  id,
  tenant_id,
  secret_key,
  kek_version,
  description,
  version,
  created_at,
  updated_at,
  created_by,
  updated_by
FROM core.vault_secrets
WHERE deleted_at IS NULL
ORDER BY secret_key ASC;

-- name: ListVaultSecretsByKEKVersion :many
SELECT * FROM core.vault_secrets
WHERE kek_version = $1
  AND deleted_at IS NULL
ORDER BY id ASC;

-- name: UpdateVaultSecretWrappedDEK :one
UPDATE core.vault_secrets
SET encrypted_dek = $3,
    dek_nonce = $4,
    kek_version = $5,
    updated_by = $6
WHERE id = $1
  AND version = $2
  AND deleted_at IS NULL
RETURNING *;

-- name: SoftDeleteVaultSecret :one
UPDATE core.vault_secrets
SET deleted_at = now(),
    updated_by = $2
WHERE secret_key = $1
  AND deleted_at IS NULL
RETURNING
  id,
  tenant_id,
  secret_key,
  kek_version,
  description,
  version,
  created_at,
  updated_at,
  deleted_at;

-- Cluster Leases (K4)
-- name: AcquireOrRenewClusterLease :one
INSERT INTO core.cluster_leases (
  lease_key,
  holder_id,
  fencing_token,
  acquired_at,
  expires_at
) VALUES (
  $1,
  $2,
  1,
  pg_catalog.clock_timestamp(),
  pg_catalog.clock_timestamp() + (sqlc.arg(ttl_ms)::bigint * interval '1 millisecond')
)
ON CONFLICT (lease_key) DO UPDATE
SET holder_id = EXCLUDED.holder_id,
    fencing_token = CASE
      WHEN core.cluster_leases.holder_id = EXCLUDED.holder_id
       AND core.cluster_leases.expires_at > pg_catalog.clock_timestamp()
        THEN core.cluster_leases.fencing_token
      ELSE core.cluster_leases.fencing_token + 1
    END,
    acquired_at = CASE
      WHEN core.cluster_leases.holder_id = EXCLUDED.holder_id
       AND core.cluster_leases.expires_at > pg_catalog.clock_timestamp()
        THEN core.cluster_leases.acquired_at
      ELSE pg_catalog.clock_timestamp()
    END,
    expires_at = EXCLUDED.expires_at
WHERE core.cluster_leases.holder_id = EXCLUDED.holder_id
   OR core.cluster_leases.expires_at <= pg_catalog.clock_timestamp()
RETURNING *;

-- name: RenewClusterLease :one
UPDATE core.cluster_leases
SET expires_at = pg_catalog.clock_timestamp() + (sqlc.arg(ttl_ms)::bigint * interval '1 millisecond')
WHERE lease_key = $1
  AND holder_id = $2
  AND fencing_token = $3
  AND expires_at > pg_catalog.clock_timestamp()
RETURNING *;

-- name: ReleaseClusterLease :execrows
UPDATE core.cluster_leases
SET expires_at = pg_catalog.clock_timestamp() - interval '1 millisecond'
WHERE lease_key = $1
  AND holder_id = $2
  AND fencing_token = $3
  AND expires_at > pg_catalog.clock_timestamp();

-- name: GetClusterLease :one
SELECT * FROM core.cluster_leases
WHERE lease_key = $1;
