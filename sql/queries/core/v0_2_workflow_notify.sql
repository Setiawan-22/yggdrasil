-- Workflow Definitions (#7)
-- name: UpsertWorkflowDefinition :one
INSERT INTO core.workflow_definitions (
  id,
  tenant_id,
  workflow_key,
  entity_type,
  def_version,
  graph_json,
  checksum,
  is_active
) VALUES (
  $1, $2, $3, $4, $5, $6, $7, $8
)
ON CONFLICT (tenant_id, workflow_key, def_version)
DO UPDATE SET
  entity_type = EXCLUDED.entity_type,
  graph_json = EXCLUDED.graph_json,
  checksum = EXCLUDED.checksum,
  is_active = EXCLUDED.is_active,
  updated_at = now()
RETURNING *;

-- name: GetActiveWorkflowDefinition :one
SELECT * FROM core.workflow_definitions
WHERE workflow_key = $1
  AND is_active = true
  AND (tenant_id IS NULL OR tenant_id = sqlc.narg('tenant_id')::uuid)
  AND (sqlc.arg('def_version')::int = 0 OR def_version = sqlc.arg('def_version')::int)
ORDER BY (tenant_id IS NOT NULL) DESC, def_version DESC
LIMIT 1;

-- Approval Policies (#7)
-- name: CreateApprovalPolicy :one
INSERT INTO core.approval_policies (
  id,
  tenant_id,
  org_unit_id,
  workflow_key,
  transition_key,
  name,
  condition_json,
  steps_json,
  is_active,
  created_by,
  updated_by
) VALUES (
  $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11
)
RETURNING *;

-- name: UpdateApprovalPolicy :one
UPDATE core.approval_policies
SET org_unit_id = $3,
    workflow_key = $4,
    transition_key = $5,
    name = $6,
    condition_json = $7,
    steps_json = $8,
    is_active = $9,
    updated_by = $10
WHERE id = $1
  AND version = $2
  AND deleted_at IS NULL
RETURNING *;

-- name: GetApprovalPolicyByID :one
SELECT * FROM core.approval_policies
WHERE id = $1
  AND deleted_at IS NULL;

-- name: ListApprovalPolicies :many
SELECT * FROM core.approval_policies
WHERE deleted_at IS NULL
  AND (sqlc.narg('workflow_key')::text IS NULL OR workflow_key = sqlc.narg('workflow_key')::text)
ORDER BY workflow_key ASC, transition_key ASC, org_unit_id NULLS LAST, created_at ASC;

-- name: ListMatchingApprovalPolicies :many
SELECT * FROM core.approval_policies
WHERE deleted_at IS NULL
  AND is_active = true
  AND workflow_key = $1
  AND transition_key = $2
  AND (org_unit_id IS NULL OR org_unit_id = sqlc.narg('org_unit_id')::uuid)
ORDER BY (org_unit_id IS NOT NULL) DESC, created_at ASC;

-- Workflow Instances (#7)
-- name: CreateWorkflowInstance :one
INSERT INTO core.workflow_instances (
  id,
  tenant_id,
  org_unit_id,
  workflow_key,
  def_version,
  entity_type,
  entity_id,
  current_state,
  status,
  current_step_order,
  created_by,
  updated_by
) VALUES (
  $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12
)
RETURNING *;

-- name: GetWorkflowInstanceByEntity :one
SELECT * FROM core.workflow_instances
WHERE entity_type = $1
  AND entity_id = $2
  AND deleted_at IS NULL;

-- name: GetWorkflowInstanceByEntityForUpdate :one
SELECT * FROM core.workflow_instances
WHERE entity_type = $1
  AND entity_id = $2
  AND deleted_at IS NULL
FOR UPDATE;

-- name: GetWorkflowInstanceByIDForUpdate :one
SELECT * FROM core.workflow_instances
WHERE id = $1
  AND deleted_at IS NULL
FOR UPDATE;

-- name: UpdateWorkflowInstanceState :one
UPDATE core.workflow_instances
SET current_state = $3,
    status = $4,
    current_step_order = $5,
    updated_by = $6
WHERE id = $1
  AND version = $2
  AND deleted_at IS NULL
RETURNING *;

-- Approval Tasks (#7)
-- name: CreateApprovalTask :one
INSERT INTO core.approval_tasks (
  id,
  tenant_id,
  instance_id,
  policy_id,
  step_order,
  required_role,
  assignee_membership_id,
  decision
) VALUES (
  $1, $2, $3, $4, $5, $6, $7, 'pending'
)
RETURNING *;

-- name: ListApprovalTasksByInstance :many
SELECT * FROM core.approval_tasks
WHERE instance_id = $1
  AND deleted_at IS NULL
ORDER BY step_order ASC, created_at ASC;

-- name: GetApprovalTaskByIDForUpdate :one
SELECT * FROM core.approval_tasks
WHERE id = $1
  AND deleted_at IS NULL
FOR UPDATE;

-- name: UpdateApprovalTaskDecision :one
UPDATE core.approval_tasks
SET decision = $3,
    decided_by_membership_id = $4,
    comment = $5,
    decided_at = now()
WHERE id = $1
  AND version = $2
  AND decision = 'pending'
  AND deleted_at IS NULL
RETURNING *;

-- name: SkipRemainingApprovalTasks :execrows
UPDATE core.approval_tasks
SET decision = 'skipped',
    decided_by_membership_id = $3,
    comment = $4,
    decided_at = now()
WHERE instance_id = $1
  AND step_order > $2
  AND decision = 'pending'
  AND deleted_at IS NULL;

-- name: ListPendingApprovalTasksForCaller :many
SELECT
  t.id,
  t.tenant_id,
  t.instance_id,
  t.policy_id,
  t.step_order,
  t.required_role,
  t.assignee_membership_id,
  t.decision,
  t.decided_by_membership_id,
  t.comment,
  t.decided_at,
  t.version,
  t.created_at,
  wi.workflow_key,
  wi.entity_type,
  wi.entity_id,
  wi.org_unit_id,
  wi.current_state
FROM core.approval_tasks t
JOIN core.workflow_instances wi
  ON wi.tenant_id = t.tenant_id
 AND wi.id = t.instance_id
WHERE t.deleted_at IS NULL
  AND wi.deleted_at IS NULL
  AND t.decision = 'pending'
  AND wi.status = 'pending_approval'
  AND t.step_order = wi.current_step_order
  AND (sqlc.narg('workflow_key')::text IS NULL OR wi.workflow_key = sqlc.narg('workflow_key')::text)
  AND (
    sqlc.arg('is_system')::boolean = true
    OR t.assignee_membership_id = sqlc.narg('membership_id')::uuid
    OR (
      t.assignee_membership_id IS NULL
      AND t.required_role = ANY(sqlc.arg('roles')::text[])
    )
  )
ORDER BY t.created_at DESC, t.step_order ASC;

-- Notification Templates (#8)
-- name: UpsertNotificationTemplate :one
INSERT INTO core.notification_templates (
  id,
  tenant_id,
  template_key,
  channel,
  locale,
  subject_tpl,
  body_tpl,
  is_active,
  created_by,
  updated_by
) VALUES (
  $1, $2, $3, $4, $5, $6, $7, $8, $9, $10
)
ON CONFLICT (tenant_id, template_key, channel, locale) WHERE deleted_at IS NULL
DO UPDATE SET
  subject_tpl = EXCLUDED.subject_tpl,
  body_tpl = EXCLUDED.body_tpl,
  is_active = EXCLUDED.is_active,
  updated_by = EXCLUDED.updated_by
RETURNING *;

-- name: ResolveNotificationTemplate :one
SELECT * FROM core.notification_templates
WHERE template_key = $1
  AND channel = $2
  AND deleted_at IS NULL
  AND is_active = true
  AND (tenant_id IS NULL OR tenant_id = sqlc.narg('tenant_id')::uuid)
  AND locale IN ($3, 'en-US')
ORDER BY
  (tenant_id IS NOT NULL) DESC,
  (locale = $3) DESC
LIMIT 1;

-- name: ListNotificationTemplates :many
SELECT * FROM core.notification_templates
WHERE deleted_at IS NULL
  AND (sqlc.narg('template_key')::text IS NULL OR template_key = sqlc.narg('template_key')::text)
  AND (sqlc.narg('tenant_id')::uuid IS NULL OR tenant_id IS NULL OR tenant_id = sqlc.narg('tenant_id')::uuid)
ORDER BY template_key ASC, channel ASC, locale ASC, tenant_id NULLS FIRST;

-- Notifications (#8)
-- name: InsertNotification :one
INSERT INTO core.notifications (
  id,
  tenant_id,
  recipient_membership_id,
  recipient_address,
  channel,
  template_key,
  title,
  body,
  payload_json,
  status,
  trace_id
) VALUES (
  $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11
)
RETURNING *;

-- name: UpdateNotificationDelivery :one
UPDATE core.notifications
SET status = $2,
    error_message = $3,
    updated_at = now()
WHERE id = $1
RETURNING *;

-- name: ListNotificationsForRecipient :many
SELECT * FROM core.notifications
WHERE recipient_membership_id = $1
  AND (sqlc.arg('unread_only')::boolean = false OR read_at IS NULL)
  AND (sqlc.narg('cursor_id')::uuid IS NULL OR id < sqlc.narg('cursor_id')::uuid)
ORDER BY id DESC
LIMIT $2;

-- name: CountUnreadNotificationsForRecipient :one
SELECT COUNT(*)::bigint FROM core.notifications
WHERE recipient_membership_id = $1
  AND read_at IS NULL;

-- name: MarkNotificationAsRead :one
UPDATE core.notifications
SET status = CASE WHEN status = 'sent' OR status = 'pending' THEN 'read' ELSE status END,
    read_at = COALESCE(read_at, now()),
    updated_at = now()
WHERE id = $1
  AND recipient_membership_id = $2
RETURNING *;

-- name: MarkAllNotificationsAsRead :execrows
UPDATE core.notifications
SET status = CASE WHEN status = 'sent' OR status = 'pending' THEN 'read' ELSE status END,
    read_at = COALESCE(read_at, now()),
    updated_at = now()
WHERE recipient_membership_id = $1
  AND read_at IS NULL;
