-- v0.3 Batch 3: Report Engine & Barcode (#9)

-- Report Definitions
-- name: UpsertReportDefinition :one
INSERT INTO core.report_definitions (
  id,
  tenant_id,
  report_key,
  name,
  entity_type,
  definition_json,
  is_active,
  created_by,
  updated_by
) VALUES (
  $1, $2, $3, $4, $5, $6, $7, $8, $9
)
ON CONFLICT (tenant_id, report_key) WHERE deleted_at IS NULL
DO UPDATE SET
  name = EXCLUDED.name,
  entity_type = EXCLUDED.entity_type,
  definition_json = EXCLUDED.definition_json,
  is_active = EXCLUDED.is_active,
  updated_by = EXCLUDED.updated_by
RETURNING *;

-- name: GetReportDefinitionByID :one
SELECT * FROM core.report_definitions
WHERE id = $1 AND deleted_at IS NULL;

-- name: GetReportDefinitionByKey :one
SELECT * FROM core.report_definitions
WHERE deleted_at IS NULL
  AND report_key = $1
  AND (sqlc.narg('active_only')::boolean IS NULL OR is_active = sqlc.narg('active_only')::boolean)
ORDER BY tenant_id NULLS LAST
LIMIT 1;

-- name: ListReportDefinitions :many
SELECT * FROM core.report_definitions
WHERE deleted_at IS NULL
  AND (sqlc.narg('entity_type')::text IS NULL OR lower(entity_type) = lower(sqlc.narg('entity_type')::text))
  AND (sqlc.narg('active_only')::boolean IS NULL OR is_active = sqlc.narg('active_only')::boolean)
ORDER BY tenant_id NULLS LAST, report_key ASC, id ASC
LIMIT $1;

-- name: SoftDeleteReportDefinition :one
UPDATE core.report_definitions
SET is_active = false,
    deleted_at = now(),
    updated_by = sqlc.narg('updated_by')::uuid
WHERE id = $1 AND deleted_at IS NULL
RETURNING *;

-- Report Runs
-- name: CreateReportRun :one
INSERT INTO core.report_runs (
  id,
  tenant_id,
  report_definition_id,
  output_format,
  query_params_json,
  status,
  trace_id,
  created_by
) VALUES (
  $1, $2, $3, $4, $5, $6, $7, $8
)
RETURNING *;

-- name: GetReportRunByID :one
SELECT * FROM core.report_runs
WHERE id = $1 AND deleted_at IS NULL;

-- name: UpdateReportRunStatus :one
UPDATE core.report_runs
SET status = $2,
    output_file_id = COALESCE(sqlc.narg('output_file_id')::uuid, output_file_id),
    error_message = sqlc.narg('error_message')::text
WHERE id = $1 AND deleted_at IS NULL
RETURNING *;

-- name: ListReportRuns :many
SELECT * FROM core.report_runs
WHERE deleted_at IS NULL
  AND (sqlc.narg('report_definition_id')::uuid IS NULL OR report_definition_id = sqlc.narg('report_definition_id')::uuid)
  AND (sqlc.narg('status')::text IS NULL OR status = sqlc.narg('status')::text)
ORDER BY created_at DESC, id DESC
LIMIT $1;
