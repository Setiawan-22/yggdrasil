-- name: InsertTicket :one
INSERT INTO app_helpdesk.tickets (
  id,
  tenant_id,
  org_unit_id,
  ticket_no,
  title,
  description,
  status,
  priority,
  estimated_cost_minor,
  currency_code,
  requester_membership_id,
  assignee_membership_id,
  attachment_file_id,
  created_by,
  updated_by
) VALUES (
  $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15
)
RETURNING *;

-- name: GetTicketByID :one
SELECT
  t.id,
  t.tenant_id,
  t.org_unit_id,
  ou.name AS org_unit_name,
  t.ticket_no,
  t.title,
  t.description,
  t.status,
  t.priority,
  t.estimated_cost_minor,
  t.currency_code,
  t.requester_membership_id,
  t.assignee_membership_id,
  t.attachment_file_id,
  t.version,
  t.created_at,
  t.updated_at,
  t.created_by,
  t.updated_by
FROM app_helpdesk.tickets t
JOIN core.org_units ou
  ON ou.tenant_id = t.tenant_id
 AND ou.id = t.org_unit_id
WHERE t.id = $1
  AND t.deleted_at IS NULL;

-- name: UpdateTicketOptimistic :one
UPDATE app_helpdesk.tickets
SET title = $3,
    description = $4,
    status = $5,
    priority = $6,
    estimated_cost_minor = $7,
    currency_code = $8,
    assignee_membership_id = $9,
    updated_by = $10
WHERE id = $1
  AND version = $2
  AND deleted_at IS NULL
RETURNING *;

-- name: UpdateTicketStatusInternal :one
UPDATE app_helpdesk.tickets
SET status = $2,
    updated_by = $3
WHERE id = $1
  AND deleted_at IS NULL
RETURNING *;

-- name: SoftDeleteTicket :one
UPDATE app_helpdesk.tickets
SET deleted_at = now(),
    updated_by = $2
WHERE id = $1
  AND deleted_at IS NULL
RETURNING *;

-- name: SetTicketPrimaryAttachment :one
UPDATE app_helpdesk.tickets
SET attachment_file_id = $2,
    updated_by = $3
WHERE id = $1
  AND deleted_at IS NULL
RETURNING *;

-- name: InsertTicketComment :one
INSERT INTO app_helpdesk.ticket_comments (
  id,
  tenant_id,
  ticket_id,
  author_membership_id,
  body,
  created_by,
  updated_by
) VALUES (
  $1, $2, $3, $4, $5, $6, $7
)
RETURNING *;

-- name: ListTicketCommentsByTicket :many
SELECT
  c.id,
  c.tenant_id,
  c.ticket_id,
  c.author_membership_id,
  COALESCE(u.display_name, u.email, '') AS author_name,
  c.body,
  c.created_at
FROM app_helpdesk.ticket_comments c
LEFT JOIN core.tenant_memberships tm
  ON tm.tenant_id = c.tenant_id
 AND tm.id = c.author_membership_id
LEFT JOIN core.users u
  ON u.id = tm.user_id
WHERE c.ticket_id = $1
  AND c.deleted_at IS NULL
ORDER BY c.created_at ASC, c.id ASC;

-- name: InsertTicketAttachment :one
INSERT INTO app_helpdesk.ticket_attachments (
  id,
  tenant_id,
  ticket_id,
  file_id,
  created_by
) VALUES (
  $1, $2, $3, $4, $5
)
ON CONFLICT (tenant_id, ticket_id, file_id) WHERE deleted_at IS NULL
DO UPDATE SET created_by = EXCLUDED.created_by
RETURNING *;

-- name: ListTicketAttachmentsByTicket :many
SELECT
  ta.id,
  ta.tenant_id,
  ta.ticket_id,
  ta.file_id,
  f.filename,
  f.mime_type,
  f.size_bytes,
  f.sha256,
  ta.created_at
FROM app_helpdesk.ticket_attachments ta
JOIN core.files f
  ON f.tenant_id = ta.tenant_id
 AND f.id = ta.file_id
WHERE ta.ticket_id = $1
  AND ta.deleted_at IS NULL
  AND f.deleted_at IS NULL
ORDER BY ta.created_at DESC, ta.id DESC;

-- name: GetQueueSummaryByStatus :many
SELECT
  t.status,
  COUNT(*)::bigint AS total
FROM app_helpdesk.tickets t
WHERE t.deleted_at IS NULL
  AND (sqlc.narg('org_unit_id')::uuid IS NULL OR t.org_unit_id = sqlc.narg('org_unit_id')::uuid)
GROUP BY t.status
ORDER BY t.status ASC;

-- name: GetQueueSummaryByBranch :many
SELECT
  ou.id AS org_unit_id,
  ou.code AS org_unit_code,
  ou.name AS org_unit_name,
  COUNT(t.id)::bigint AS total_count,
  COUNT(t.id) FILTER (WHERE t.status = 'open')::bigint AS open_count,
  COUNT(t.id) FILTER (WHERE t.status = 'in_progress')::bigint AS in_progress_count,
  COUNT(t.id) FILTER (WHERE t.status = 'resolved')::bigint AS resolved_count,
  COUNT(t.id) FILTER (WHERE t.status = 'closed')::bigint AS closed_count
FROM core.org_units ou
LEFT JOIN app_helpdesk.tickets t
  ON t.tenant_id = ou.tenant_id
 AND t.org_unit_id = ou.id
 AND t.deleted_at IS NULL
WHERE ou.deleted_at IS NULL
  AND ou.kind IN ('branch', 'company')
  AND (sqlc.narg('org_unit_id')::uuid IS NULL OR ou.id = sqlc.narg('org_unit_id')::uuid)
GROUP BY ou.id, ou.code, ou.name, ou.path
ORDER BY ou.path ASC;

-- name: ListActiveBranches :many
SELECT
  id,
  tenant_id,
  parent_id,
  kind,
  code,
  name,
  path
FROM core.org_units
WHERE deleted_at IS NULL
  AND kind IN ('company', 'branch')
ORDER BY path ASC;

-- name: GetBranchByID :one
SELECT
  id,
  tenant_id,
  parent_id,
  kind,
  code,
  name,
  path
FROM core.org_units
WHERE id = $1
  AND deleted_at IS NULL;

-- name: GetMembershipByID :one
SELECT
  id,
  tenant_id,
  user_id,
  default_org_unit_id,
  roles,
  status
FROM core.tenant_memberships
WHERE id = $1
  AND deleted_at IS NULL;
