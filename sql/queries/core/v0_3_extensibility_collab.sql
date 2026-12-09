-- v0.3 Batch 2: Custom Fields (#15), Bulk IO (#16), Collaboration (K11), & File Pipeline (K13)

-- Files Processing (K13)
-- name: UpdateFileScanResult :one
UPDATE core.files
SET scan_status = $2,
    scanned_at = now(),
    updated_by = sqlc.narg('updated_by')::uuid
WHERE id = $1 AND deleted_at IS NULL
RETURNING *;

-- name: UpdateFileThumbnail :one
UPDATE core.files
SET thumbnail_object_key = $2,
    updated_by = sqlc.narg('updated_by')::uuid
WHERE id = $1 AND deleted_at IS NULL
RETURNING *;

-- Custom Field Definitions (#15)
-- name: CreateCustomFieldDefinition :one
INSERT INTO core.custom_field_definitions (
  id,
  tenant_id,
  entity_type,
  field_key,
  label,
  i18n_key,
  field_type,
  options_json,
  is_required,
  display_order,
  is_active,
  created_by,
  updated_by
) VALUES (
  $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13
)
RETURNING *;

-- name: UpdateCustomFieldDefinition :one
UPDATE core.custom_field_definitions
SET label = $3,
    i18n_key = $4,
    field_type = $5,
    options_json = $6,
    is_required = $7,
    display_order = $8,
    is_active = $9,
    updated_by = $10
WHERE id = $1 AND version = $2 AND deleted_at IS NULL
RETURNING *;

-- name: GetCustomFieldDefinitionByID :one
SELECT * FROM core.custom_field_definitions
WHERE id = $1 AND deleted_at IS NULL;

-- name: ListCustomFieldDefinitionsByEntity :many
SELECT * FROM core.custom_field_definitions
WHERE deleted_at IS NULL
  AND (sqlc.narg('entity_type')::text IS NULL OR lower(entity_type) = lower(sqlc.narg('entity_type')::text))
ORDER BY entity_type ASC, display_order ASC, field_key ASC;

-- name: ListActiveCustomFieldDefinitionsByEntity :many
SELECT * FROM core.custom_field_definitions
WHERE deleted_at IS NULL
  AND is_active = true
  AND lower(entity_type) = lower(sqlc.arg('entity_type')::text)
ORDER BY display_order ASC, field_key ASC;

-- name: SoftDeleteCustomFieldDefinition :one
UPDATE core.custom_field_definitions
SET is_active = false,
    deleted_at = now(),
    updated_by = sqlc.narg('updated_by')::uuid
WHERE id = $1 AND deleted_at IS NULL
RETURNING *;

-- Bulk Jobs (#16)
-- name: CreateBulkJob :one
INSERT INTO core.bulk_jobs (
  id,
  tenant_id,
  job_kind,
  entity_type,
  format,
  source_file_id,
  dry_run,
  status,
  trace_id,
  created_by
) VALUES (
  $1, $2, $3, $4, $5, $6, $7, $8, $9, $10
)
RETURNING *;

-- name: GetBulkJobByID :one
SELECT * FROM core.bulk_jobs
WHERE id = $1 AND deleted_at IS NULL;

-- name: ListBulkJobs :many
SELECT * FROM core.bulk_jobs
WHERE deleted_at IS NULL
  AND (sqlc.narg('entity_type')::text IS NULL OR lower(entity_type) = lower(sqlc.narg('entity_type')::text))
  AND (sqlc.narg('status')::text IS NULL OR status = sqlc.narg('status')::text)
ORDER BY created_at DESC, id DESC
LIMIT $1;

-- name: UpdateBulkJobProgress :one
UPDATE core.bulk_jobs
SET status = $2,
    total_rows = $3,
    processed_rows = $4,
    success_rows = $5,
    error_rows = $6
WHERE id = $1 AND deleted_at IS NULL
RETURNING *;

-- name: CompleteBulkJob :one
UPDATE core.bulk_jobs
SET status = $2,
    total_rows = $3,
    processed_rows = $4,
    success_rows = $5,
    error_rows = $6,
    result_file_id = $7,
    error_summary_json = $8
WHERE id = $1 AND deleted_at IS NULL
RETURNING *;

-- Generic Entity Comments (K11)
-- name: CreateEntityComment :one
INSERT INTO core.entity_comments (
  id,
  tenant_id,
  entity_type,
  entity_id,
  parent_comment_id,
  author_membership_id,
  body,
  is_internal,
  created_by,
  updated_by
) VALUES (
  $1, $2, $3, $4, $5, $6, $7, $8, $9, $10
)
RETURNING *;

-- name: GetEntityCommentByID :one
SELECT * FROM core.entity_comments
WHERE id = $1 AND deleted_at IS NULL;

-- name: ListEntityComments :many
SELECT * FROM core.entity_comments
WHERE deleted_at IS NULL
  AND lower(entity_type) = lower(sqlc.arg('entity_type')::text)
  AND entity_id = $1
  AND (sqlc.arg('include_internal')::boolean OR is_internal = false)
ORDER BY created_at ASC, id ASC
LIMIT $2;

-- name: SoftDeleteEntityComment :one
UPDATE core.entity_comments
SET deleted_at = now(),
    updated_by = sqlc.narg('updated_by')::uuid
WHERE id = $1 AND deleted_at IS NULL
RETURNING *;

-- Generic Entity Attachments (K11)
-- name: CreateEntityAttachment :one
INSERT INTO core.entity_attachments (
  id,
  tenant_id,
  entity_type,
  entity_id,
  file_id,
  uploaded_by_membership_id,
  created_by,
  updated_by
) VALUES (
  $1, $2, $3, $4, $5, $6, $7, $8
)
RETURNING *;

-- name: GetEntityAttachmentByID :one
SELECT * FROM core.entity_attachments
WHERE id = $1 AND deleted_at IS NULL;

-- name: ListEntityAttachments :many
SELECT
  ea.id,
  ea.tenant_id,
  ea.entity_type,
  ea.entity_id,
  ea.file_id,
  ea.uploaded_by_membership_id,
  ea.created_at,
  f.filename,
  f.mime_type,
  f.size_bytes,
  f.scan_status,
  f.thumbnail_object_key
FROM core.entity_attachments ea
JOIN core.files f
  ON f.tenant_id = ea.tenant_id
 AND f.id = ea.file_id
WHERE ea.deleted_at IS NULL
  AND f.deleted_at IS NULL
  AND lower(ea.entity_type) = lower(sqlc.arg('entity_type')::text)
  AND ea.entity_id = $1
ORDER BY ea.created_at ASC, ea.id ASC;

-- name: SoftDeleteEntityAttachment :one
UPDATE core.entity_attachments
SET deleted_at = now(),
    updated_by = sqlc.narg('updated_by')::uuid
WHERE id = $1 AND deleted_at IS NULL
RETURNING *;

-- Generic Entity Activities Timeline (K11)
-- name: CreateEntityActivity :one
INSERT INTO core.entity_activities (
  id,
  tenant_id,
  entity_type,
  entity_id,
  actor_membership_id,
  activity_type,
  summary,
  metadata_json,
  trace_id
) VALUES (
  $1, $2, $3, $4, $5, $6, $7, $8, $9
)
RETURNING *;

-- name: ListEntityActivities :many
SELECT * FROM core.entity_activities
WHERE deleted_at IS NULL
  AND lower(entity_type) = lower(sqlc.arg('entity_type')::text)
  AND entity_id = $1
ORDER BY created_at DESC, id DESC
LIMIT $2;
