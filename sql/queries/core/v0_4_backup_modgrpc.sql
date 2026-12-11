-- name: UpsertBackupSchedule :one
INSERT INTO core.backup_schedules (
  id,
  name,
  cron_expr,
  retention_count,
  storage_prefix,
  include_globals,
  is_active,
  created_by,
  updated_by
) VALUES (
  sqlc.arg(id),
  sqlc.arg(name),
  sqlc.arg(cron_expr),
  sqlc.arg(retention_count),
  sqlc.arg(storage_prefix),
  sqlc.arg(include_globals),
  sqlc.arg(is_active),
  sqlc.narg(actor_id),
  sqlc.narg(actor_id)
)
ON CONFLICT (lower(name)) WHERE deleted_at IS NULL
DO UPDATE SET
  cron_expr = EXCLUDED.cron_expr,
  retention_count = EXCLUDED.retention_count,
  storage_prefix = EXCLUDED.storage_prefix,
  include_globals = EXCLUDED.include_globals,
  is_active = EXCLUDED.is_active,
  updated_by = EXCLUDED.updated_by
RETURNING *;

-- name: ListBackupSchedules :many
SELECT *
FROM core.backup_schedules
WHERE deleted_at IS NULL
ORDER BY lower(name) ASC;

-- name: GetBackupScheduleByID :one
SELECT *
FROM core.backup_schedules
WHERE id = sqlc.arg(id)
  AND deleted_at IS NULL
LIMIT 1;

-- name: CreateBackupRun :one
INSERT INTO core.backup_runs (
  id,
  schedule_id,
  trigger_kind,
  status,
  object_key,
  triggered_by
) VALUES (
  sqlc.arg(id),
  sqlc.narg(schedule_id),
  sqlc.arg(trigger_kind),
  'queued',
  sqlc.arg(object_key),
  sqlc.narg(triggered_by)
)
RETURNING *;

-- name: MarkBackupRunRunning :one
UPDATE core.backup_runs
SET status = 'running',
    started_at = now(),
    error_message = NULL
WHERE id = sqlc.arg(id)
  AND status = 'queued'
RETURNING *;

-- name: CompleteBackupRun :one
UPDATE core.backup_runs
SET status = 'completed',
    object_key = sqlc.arg(object_key),
    size_bytes = sqlc.arg(size_bytes),
    sha256_checksum = sqlc.arg(sha256_checksum),
    pg_version = sqlc.arg(pg_version),
    finished_at = now(),
    error_message = NULL
WHERE id = sqlc.arg(id)
RETURNING *;

-- name: FailBackupRun :one
UPDATE core.backup_runs
SET status = 'failed',
    finished_at = now(),
    error_message = sqlc.arg(error_message)
WHERE id = sqlc.arg(id)
RETURNING *;

-- name: GetBackupRunByID :one
SELECT *
FROM core.backup_runs
WHERE id = sqlc.arg(id)
LIMIT 1;

-- name: GetBackupRunByObjectKey :one
SELECT *
FROM core.backup_runs
WHERE object_key = sqlc.arg(object_key)
  AND status = 'completed'
ORDER BY created_at DESC
LIMIT 1;

-- name: ListBackupRuns :many
SELECT *
FROM core.backup_runs
WHERE (sqlc.arg(status_filter)::text = '' OR status = sqlc.arg(status_filter)::text)
ORDER BY created_at DESC, id DESC
LIMIT sqlc.arg(row_limit);

-- name: ListCompletedBackupRunsOldest :many
SELECT *
FROM core.backup_runs
WHERE status = 'completed'
  AND object_key <> ''
ORDER BY created_at DESC, id DESC
OFFSET sqlc.arg(keep_count);

-- name: DeleteBackupRun :exec
DELETE FROM core.backup_runs
WHERE id = sqlc.arg(id);

-- name: UpsertExternalModule :one
INSERT INTO core.external_modules (
  id,
  module_key,
  display_name,
  endpoint_url,
  capabilities,
  auth_secret_ciphertext,
  status
) VALUES (
  sqlc.arg(id),
  sqlc.arg(module_key),
  sqlc.arg(display_name),
  sqlc.arg(endpoint_url),
  sqlc.arg(capabilities),
  sqlc.narg(auth_secret_ciphertext),
  'active'
)
ON CONFLICT (lower(module_key)) WHERE deleted_at IS NULL
DO UPDATE SET
  display_name = EXCLUDED.display_name,
  endpoint_url = EXCLUDED.endpoint_url,
  capabilities = EXCLUDED.capabilities,
  auth_secret_ciphertext = COALESCE(EXCLUDED.auth_secret_ciphertext, core.external_modules.auth_secret_ciphertext)
RETURNING *;

-- name: ListExternalModules :many
SELECT *
FROM core.external_modules
WHERE deleted_at IS NULL
ORDER BY lower(module_key) ASC;

-- name: GetExternalModuleByID :one
SELECT *
FROM core.external_modules
WHERE id = sqlc.arg(id)
  AND deleted_at IS NULL
LIMIT 1;

-- name: UpdateExternalModuleHealth :one
UPDATE core.external_modules
SET status = sqlc.arg(status),
    last_health_at = now(),
    last_health_error = sqlc.narg(last_health_error)
WHERE id = sqlc.arg(id)
  AND deleted_at IS NULL
RETURNING *;

-- name: SetExternalModuleStatus :one
UPDATE core.external_modules
SET status = sqlc.arg(status)
WHERE id = sqlc.arg(id)
  AND deleted_at IS NULL
RETURNING *;
