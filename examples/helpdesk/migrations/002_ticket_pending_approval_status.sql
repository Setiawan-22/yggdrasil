-- 002_ticket_pending_approval_status.sql
-- Expand-only constraint update allowing workflow 'pending_approval' state on app_helpdesk.tickets
-- with ZERO new workflow/approval tables inside app_helpdesk (managed strictly in core.* via kernel/workflow).

ALTER TABLE app_helpdesk.tickets
  DROP CONSTRAINT IF EXISTS tickets_status_check;

ALTER TABLE app_helpdesk.tickets
  ADD CONSTRAINT tickets_status_check
  CHECK (status IN ('open', 'pending_approval', 'in_progress', 'resolved', 'closed'));
