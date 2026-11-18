-- name: CreateUser :one
INSERT INTO core.users (id, email, display_name)
VALUES ($1, $2, $3)
RETURNING *;

-- name: GetUserByID :one
SELECT * FROM core.users
WHERE id = $1 AND deleted_at IS NULL;

-- name: CreateTenantMembership :one
INSERT INTO core.tenant_memberships (id, tenant_id, user_id, role)
VALUES ($1, $2, $3, $4)
RETURNING *;

-- name: ListTenantMemberships :many
SELECT * FROM core.tenant_memberships
WHERE deleted_at IS NULL
ORDER BY created_at ASC;

-- name: CreateTicket :one
INSERT INTO app_demo.tickets (id, tenant_id, title, status, created_by)
VALUES ($1, $2, $3, $4, $5)
RETURNING *;

-- name: GetTicketByID :one
SELECT * FROM app_demo.tickets
WHERE id = $1 AND deleted_at IS NULL;

-- name: ListActiveTickets :many
SELECT * FROM app_demo.tickets
WHERE deleted_at IS NULL
ORDER BY created_at DESC;

-- name: UpdateTicket :one
UPDATE app_demo.tickets
SET title = $3,
    status = $4,
    version = version + 1,
    updated_at = now()
WHERE id = $1 AND version = $2 AND deleted_at IS NULL
RETURNING *;

-- name: SoftDeleteTicket :one
UPDATE app_demo.tickets
SET deleted_at = now(),
    version = version + 1,
    updated_at = now()
WHERE id = $1 AND version = $2 AND deleted_at IS NULL
RETURNING *;

-- name: HardDeleteTicket :execrows
DELETE FROM app_demo.tickets
WHERE id = $1;

-- name: ListAuditLogsByTraceID :many
SELECT * FROM core.audit_logs
WHERE trace_id = $1
ORDER BY seq ASC;

-- name: ListAuditLogsByRecordID :many
SELECT * FROM core.audit_logs
WHERE record_id = $1
ORDER BY seq ASC;
