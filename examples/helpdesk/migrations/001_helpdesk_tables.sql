-- 001_helpdesk_tables.sql
-- Helpdesk reference application tables (ERD_V0_1.md Rev 3):
-- app_helpdesk.tickets, app_helpdesk.ticket_comments, app_helpdesk.ticket_attachments
-- with composite tenant FKs, fail-closed NULLIF FORCE RLS, audit & version triggers.

CREATE SCHEMA IF NOT EXISTS app_helpdesk;

-- 1. Helpdesk Tickets
CREATE TABLE app_helpdesk.tickets (
  id UUID PRIMARY KEY DEFAULT core.uuidv7(),
  tenant_id UUID NOT NULL REFERENCES core.tenants(id) ON DELETE RESTRICT,
  org_unit_id UUID NOT NULL,
  ticket_no TEXT NOT NULL,
  title TEXT NOT NULL,
  description TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL DEFAULT 'open' CHECK (status IN ('open', 'in_progress', 'resolved', 'closed')),
  priority SMALLINT NOT NULL DEFAULT 3 CHECK (priority BETWEEN 1 AND 4),
  estimated_cost_minor BIGINT NOT NULL DEFAULT 0 CHECK (estimated_cost_minor >= 0),
  currency_code CHAR(3) NOT NULL DEFAULT 'IDR',
  requester_membership_id UUID NOT NULL,
  assignee_membership_id UUID,
  attachment_file_id UUID,
  version BIGINT NOT NULL DEFAULT 1,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  created_by UUID,
  updated_by UUID,
  deleted_at TIMESTAMPTZ,
  CONSTRAINT uq_tickets_tenant_id UNIQUE (tenant_id, id),
  CONSTRAINT uq_tickets_tenant_ticket_no UNIQUE (tenant_id, ticket_no),
  CONSTRAINT fk_tickets_org_unit FOREIGN KEY (tenant_id, org_unit_id)
    REFERENCES core.org_units(tenant_id, id) ON DELETE RESTRICT,
  CONSTRAINT fk_tickets_requester_membership FOREIGN KEY (tenant_id, requester_membership_id)
    REFERENCES core.tenant_memberships(tenant_id, id) ON DELETE RESTRICT,
  CONSTRAINT fk_tickets_assignee_membership FOREIGN KEY (tenant_id, assignee_membership_id)
    REFERENCES core.tenant_memberships(tenant_id, id) ON DELETE RESTRICT,
  CONSTRAINT fk_tickets_attachment_file FOREIGN KEY (tenant_id, attachment_file_id)
    REFERENCES core.files(tenant_id, id) ON DELETE RESTRICT
);

CREATE INDEX idx_tickets_tenant_org_unit_created
  ON app_helpdesk.tickets (tenant_id, org_unit_id, created_at DESC)
  WHERE deleted_at IS NULL;
CREATE INDEX idx_tickets_tenant_status
  ON app_helpdesk.tickets (tenant_id, status)
  WHERE deleted_at IS NULL;
CREATE INDEX idx_tickets_tenant_requester
  ON app_helpdesk.tickets (tenant_id, requester_membership_id);
CREATE INDEX idx_tickets_tenant_assignee
  ON app_helpdesk.tickets (tenant_id, assignee_membership_id)
  WHERE assignee_membership_id IS NOT NULL;
CREATE INDEX idx_tickets_tenant_attachment_file
  ON app_helpdesk.tickets (tenant_id, attachment_file_id)
  WHERE attachment_file_id IS NOT NULL;

CREATE TRIGGER trg_tickets_touch
  BEFORE UPDATE ON app_helpdesk.tickets
  FOR EACH ROW EXECUTE FUNCTION core.touch_version_and_updated_at();

CREATE TRIGGER audit_helpdesk_tickets
  AFTER INSERT OR UPDATE OR DELETE ON app_helpdesk.tickets
  FOR EACH ROW EXECUTE FUNCTION core.audit_trigger_func();

-- 2. Ticket Comments
CREATE TABLE app_helpdesk.ticket_comments (
  id UUID PRIMARY KEY DEFAULT core.uuidv7(),
  tenant_id UUID NOT NULL,
  ticket_id UUID NOT NULL,
  author_membership_id UUID NOT NULL,
  body TEXT NOT NULL CHECK (char_length(trim(body)) >= 1),
  version BIGINT NOT NULL DEFAULT 1,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  created_by UUID,
  updated_by UUID,
  deleted_at TIMESTAMPTZ,
  CONSTRAINT fk_ticket_comments_ticket FOREIGN KEY (tenant_id, ticket_id)
    REFERENCES app_helpdesk.tickets(tenant_id, id) ON DELETE RESTRICT,
  CONSTRAINT fk_ticket_comments_author_membership FOREIGN KEY (tenant_id, author_membership_id)
    REFERENCES core.tenant_memberships(tenant_id, id) ON DELETE RESTRICT
);

CREATE INDEX idx_ticket_comments_tenant_ticket_created
  ON app_helpdesk.ticket_comments (tenant_id, ticket_id, created_at ASC)
  WHERE deleted_at IS NULL;
CREATE INDEX idx_ticket_comments_tenant_author
  ON app_helpdesk.ticket_comments (tenant_id, author_membership_id);

CREATE TRIGGER trg_ticket_comments_touch
  BEFORE UPDATE ON app_helpdesk.ticket_comments
  FOR EACH ROW EXECUTE FUNCTION core.touch_version_and_updated_at();

CREATE TRIGGER audit_helpdesk_ticket_comments
  AFTER INSERT OR UPDATE OR DELETE ON app_helpdesk.ticket_comments
  FOR EACH ROW EXECUTE FUNCTION core.audit_trigger_func();

-- 3. Ticket Attachments (junction table per ERD_V0_1.md R3-16)
CREATE TABLE app_helpdesk.ticket_attachments (
  id UUID PRIMARY KEY DEFAULT core.uuidv7(),
  tenant_id UUID NOT NULL,
  ticket_id UUID NOT NULL,
  file_id UUID NOT NULL,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  created_by UUID,
  deleted_at TIMESTAMPTZ,
  CONSTRAINT fk_ticket_attachments_ticket FOREIGN KEY (tenant_id, ticket_id)
    REFERENCES app_helpdesk.tickets(tenant_id, id) ON DELETE RESTRICT,
  CONSTRAINT fk_ticket_attachments_file FOREIGN KEY (tenant_id, file_id)
    REFERENCES core.files(tenant_id, id) ON DELETE RESTRICT
);

CREATE UNIQUE INDEX uq_ticket_attachments_active
  ON app_helpdesk.ticket_attachments (tenant_id, ticket_id, file_id)
  WHERE deleted_at IS NULL;
CREATE INDEX idx_ticket_attachments_tenant_file
  ON app_helpdesk.ticket_attachments (tenant_id, file_id);

CREATE TRIGGER audit_helpdesk_ticket_attachments
  AFTER INSERT OR UPDATE OR DELETE ON app_helpdesk.ticket_attachments
  FOR EACH ROW EXECUTE FUNCTION core.audit_trigger_func();

-- Fail-closed tenant isolation RLS on all app_helpdesk tables
ALTER TABLE app_helpdesk.tickets ENABLE ROW LEVEL SECURITY;
ALTER TABLE app_helpdesk.tickets FORCE ROW LEVEL SECURITY;

ALTER TABLE app_helpdesk.ticket_comments ENABLE ROW LEVEL SECURITY;
ALTER TABLE app_helpdesk.ticket_comments FORCE ROW LEVEL SECURITY;

ALTER TABLE app_helpdesk.ticket_attachments ENABLE ROW LEVEL SECURITY;
ALTER TABLE app_helpdesk.ticket_attachments FORCE ROW LEVEL SECURITY;

CREATE POLICY tenant_isolation ON app_helpdesk.tickets
  FOR ALL
  USING (tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid)
  WITH CHECK (tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid);

CREATE POLICY tenant_isolation ON app_helpdesk.ticket_comments
  FOR ALL
  USING (tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid)
  WITH CHECK (tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid);

CREATE POLICY tenant_isolation ON app_helpdesk.ticket_attachments
  FOR ALL
  USING (tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid)
  WITH CHECK (tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid);

-- Least-privilege runtime grants for ygg_app
GRANT USAGE ON SCHEMA app_helpdesk TO ygg_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON
  app_helpdesk.tickets,
  app_helpdesk.ticket_comments,
  app_helpdesk.ticket_attachments
TO ygg_app;
