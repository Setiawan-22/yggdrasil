-- name: ListAuditLogsByTraceID :many
SELECT * FROM core.audit_logs
WHERE trace_id = $1
ORDER BY seq ASC;

-- name: ListAuditLogsByRecordID :many
SELECT * FROM core.audit_logs
WHERE record_id = $1
ORDER BY seq ASC;

-- name: ListAuditLogsByTenant :many
SELECT * FROM core.audit_logs
WHERE tenant_id = $1
ORDER BY seq DESC
LIMIT $2;
