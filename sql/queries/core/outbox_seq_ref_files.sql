-- name: EnqueueOutboxEvent :one
INSERT INTO core.outbox_events (
  id, tenant_id, topic, idempotency_key, payload, trace_id
) VALUES (
  $1, $2, $3, $4, $5, $6
)
RETURNING *;

-- name: GetOutboxEventByID :one
SELECT * FROM core.outbox_events
WHERE id = $1;

-- name: ClaimPendingOutboxEvents :many
SELECT * FROM core.outbox_events
WHERE published_at IS NULL
  AND status = 'pending'
  AND next_attempt_at <= now()
ORDER BY next_attempt_at ASC, created_at ASC
LIMIT $1
FOR UPDATE SKIP LOCKED;

-- name: ClaimPendingOutboxEventsByTopicPrefix :many
SELECT * FROM core.outbox_events
WHERE published_at IS NULL
  AND status = 'pending'
  AND next_attempt_at <= now()
  AND starts_with(topic, sqlc.arg(topic_prefix)::text)
ORDER BY next_attempt_at ASC, created_at ASC
LIMIT sqlc.arg(batch_limit)
FOR UPDATE SKIP LOCKED;

-- name: MarkOutboxEventPublished :exec
UPDATE core.outbox_events
SET status = 'published',
    published_at = now()
WHERE id = $1;

-- name: MarkOutboxEventFailed :exec
UPDATE core.outbox_events
SET attempts = attempts + 1,
    status = CASE WHEN attempts + 1 >= $2 THEN 'dead_letter' ELSE 'pending' END,
    next_attempt_at = $3,
    last_error = $4
WHERE id = $1;

-- name: PurgePublishedOutboxEvents :execrows
DELETE FROM core.outbox_events
WHERE status = 'published'
  AND published_at < $1;

-- name: UpsertSequence :one
INSERT INTO core.sequences (
  id, tenant_id, org_unit_id, scope_key, prefix, current_value, pad_length
) VALUES (
  $1, $2, $3, $4, $5, $6, $7
)
ON CONFLICT (tenant_id, org_unit_id, scope_key) DO UPDATE
SET prefix = EXCLUDED.prefix,
    pad_length = EXCLUDED.pad_length,
    updated_at = now()
RETURNING *;

-- name: IncrementOrCreateSequence :one
INSERT INTO core.sequences (
  id, tenant_id, org_unit_id, scope_key, prefix, current_value, pad_length
) VALUES (
  $1, $2, $3, $4, $5, 1, $6
)
ON CONFLICT (tenant_id, org_unit_id, scope_key) DO UPDATE
SET current_value = core.sequences.current_value + 1,
    prefix = EXCLUDED.prefix,
    pad_length = EXCLUDED.pad_length,
    updated_at = now()
RETURNING *;

-- name: NextSequenceValue :one
UPDATE core.sequences
SET current_value = current_value + 1,
    updated_at = now()
WHERE tenant_id = $1
  AND org_unit_id IS NOT DISTINCT FROM $2
  AND scope_key = $3
RETURNING *;

-- name: RegisterReference :one
INSERT INTO core.reference_registry (
  id, tenant_id, source_module, source_entity, source_id, target_entity, target_id
) VALUES (
  $1, $2, $3, $4, $5, $6, $7
)
ON CONFLICT (tenant_id, source_entity, source_id, target_entity, target_id) DO UPDATE
SET source_module = EXCLUDED.source_module
RETURNING *;

-- name: UnregisterReference :execrows
DELETE FROM core.reference_registry
WHERE source_entity = $1
  AND source_id = $2
  AND target_entity = $3
  AND target_id = $4;

-- name: UnregisterAllReferencesBySource :execrows
DELETE FROM core.reference_registry
WHERE source_entity = $1
  AND source_id = $2;

-- name: CountReferencesToTarget :one
SELECT count(*) FROM core.reference_registry
WHERE target_entity = $1 AND target_id = $2;

-- name: ListReferencesToTarget :many
SELECT * FROM core.reference_registry
WHERE target_entity = $1 AND target_id = $2
ORDER BY created_at ASC;

-- name: CreateFile :one
INSERT INTO core.files (
  id, tenant_id, storage_driver, object_key, filename, mime_type, size_bytes, sha256, created_by, updated_by
) VALUES (
  $1, $2, $3, $4, $5, $6, $7, $8, $9, $10
)
RETURNING *;

-- name: GetFileByID :one
SELECT * FROM core.files
WHERE id = $1 AND deleted_at IS NULL;

-- name: GetFileByObjectKey :one
SELECT * FROM core.files
WHERE object_key = $1 AND deleted_at IS NULL;

-- name: ListFiles :many
SELECT * FROM core.files
WHERE deleted_at IS NULL
ORDER BY created_at DESC, id DESC
LIMIT $1;

-- name: SoftDeleteFile :one
UPDATE core.files
SET deleted_at = now(),
    updated_by = $3
WHERE id = $1 AND version = $2 AND deleted_at IS NULL
RETURNING *;

-- name: GetSeederHistory :one
SELECT * FROM core.seeder_history
WHERE seeder_key = $1 AND tenant_id IS NOT DISTINCT FROM $2;

-- name: UpsertSeederHistory :one
INSERT INTO core.seeder_history (
  id, seeder_key, tenant_id, checksum
) VALUES (
  $1, $2, $3, $4
)
ON CONFLICT (seeder_key, tenant_id) DO UPDATE
SET checksum = EXCLUDED.checksum,
    applied_at = now()
RETURNING *;
