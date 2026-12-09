-- 009_v0_3_report_barcode.sql
-- Yggdrasil Engine v0.3 Batch 3 schema extensions (ERD_V0_3.md):
-- - 2 new tables: core.report_definitions, core.report_runs
-- - Fail-closed ENABLE + FORCE ROW LEVEL SECURITY (with global template support on report_definitions)
-- - Composite FKs where applicable, explicit FK indexes, touch/audit triggers
-- - v0.3 Batch 3 permission catalog codes and ygg_app grants

-- 1. Report Definitions (#9)
CREATE TABLE core.report_definitions (
  id UUID PRIMARY KEY DEFAULT core.uuidv7(),
  tenant_id UUID REFERENCES core.tenants(id) ON DELETE RESTRICT,
  report_key TEXT NOT NULL,
  name TEXT NOT NULL,
  entity_type TEXT,
  definition_json JSONB NOT NULL DEFAULT '{}'::jsonb,
  is_active BOOLEAN NOT NULL DEFAULT true,
  version BIGINT NOT NULL DEFAULT 1,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  created_by UUID,
  updated_by UUID,
  deleted_at TIMESTAMPTZ
);

CREATE UNIQUE INDEX uq_report_definitions_scope_key_active
  ON core.report_definitions (tenant_id, report_key) NULLS NOT DISTINCT
  WHERE deleted_at IS NULL;
CREATE INDEX idx_report_definitions_tenant_entity_active
  ON core.report_definitions (tenant_id, entity_type, is_active)
  WHERE deleted_at IS NULL;

CREATE TRIGGER trg_report_definitions_touch
  BEFORE UPDATE ON core.report_definitions
  FOR EACH ROW EXECUTE FUNCTION core.touch_version_and_updated_at();

CREATE TRIGGER audit_core_report_definitions
  AFTER INSERT OR UPDATE OR DELETE ON core.report_definitions
  FOR EACH ROW EXECUTE FUNCTION core.audit_trigger_func();

-- 2. Report Runs (#9)
CREATE TABLE core.report_runs (
  id UUID PRIMARY KEY DEFAULT core.uuidv7(),
  tenant_id UUID NOT NULL REFERENCES core.tenants(id) ON DELETE RESTRICT,
  report_definition_id UUID NOT NULL,
  output_format TEXT NOT NULL CHECK (output_format IN ('pdf', 'xlsx', 'csv')),
  query_params_json JSONB NOT NULL DEFAULT '{}'::jsonb,
  output_file_id UUID,
  status TEXT NOT NULL DEFAULT 'queued' CHECK (status IN ('queued', 'running', 'completed', 'failed')),
  error_message TEXT,
  trace_id TEXT,
  version BIGINT NOT NULL DEFAULT 1,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  created_by UUID,
  deleted_at TIMESTAMPTZ,
  CONSTRAINT uq_report_runs_tenant_id UNIQUE (tenant_id, id),
  CONSTRAINT fk_report_runs_definition FOREIGN KEY (report_definition_id)
    REFERENCES core.report_definitions(id) ON DELETE RESTRICT,
  CONSTRAINT fk_report_runs_output_file FOREIGN KEY (tenant_id, output_file_id)
    REFERENCES core.files(tenant_id, id) ON DELETE RESTRICT
);

CREATE INDEX idx_report_runs_tenant_created
  ON core.report_runs (tenant_id, created_at DESC)
  WHERE deleted_at IS NULL;
CREATE INDEX idx_report_runs_definition
  ON core.report_runs (report_definition_id);
CREATE INDEX idx_report_runs_tenant_output_file
  ON core.report_runs (tenant_id, output_file_id);
CREATE INDEX idx_report_runs_tenant_status
  ON core.report_runs (tenant_id, status)
  WHERE deleted_at IS NULL;

CREATE TRIGGER trg_report_runs_touch
  BEFORE UPDATE ON core.report_runs
  FOR EACH ROW EXECUTE FUNCTION core.touch_version_and_updated_at();

-- 3. Fail-closed ENABLE + FORCE ROW LEVEL SECURITY
ALTER TABLE core.report_definitions ENABLE ROW LEVEL SECURITY;
ALTER TABLE core.report_definitions FORCE ROW LEVEL SECURITY;

ALTER TABLE core.report_runs ENABLE ROW LEVEL SECURITY;
ALTER TABLE core.report_runs FORCE ROW LEVEL SECURITY;

CREATE POLICY report_definitions_select ON core.report_definitions
  FOR SELECT
  USING (
    tenant_id IS NULL
    OR tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid
  );

CREATE POLICY report_definitions_insert ON core.report_definitions
  FOR INSERT
  WITH CHECK (
    tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid
    OR (tenant_id IS NULL AND pg_catalog.current_setting('app.principal_type', true) = 'System')
  );

CREATE POLICY report_definitions_update ON core.report_definitions
  FOR UPDATE
  USING (
    tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid
    OR (tenant_id IS NULL AND pg_catalog.current_setting('app.principal_type', true) = 'System')
  )
  WITH CHECK (
    tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid
    OR (tenant_id IS NULL AND pg_catalog.current_setting('app.principal_type', true) = 'System')
  );

CREATE POLICY report_definitions_delete ON core.report_definitions
  FOR DELETE
  USING (
    tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid
    OR (tenant_id IS NULL AND pg_catalog.current_setting('app.principal_type', true) = 'System')
  );

CREATE POLICY tenant_isolation ON core.report_runs
  FOR ALL
  USING (tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid)
  WITH CHECK (tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid);

-- 4. Seed v0.3 Batch 3 permission catalog codes
INSERT INTO core.permissions (code, module, resource, action, description)
VALUES
  ('core.report.read', 'report', 'definition', 'read', 'View report definitions and report run history'),
  ('core.report.manage', 'report', 'definition', 'manage', 'Create, update, and delete report definitions'),
  ('core.report.run', 'report', 'run', 'execute', 'Execute reports and download generated report outputs'),
  ('core.barcode.render', 'barcode', 'render', 'execute', 'Render 1D and 2D barcodes as SVG or PNG')
ON CONFLICT (code) DO NOTHING;

-- 5. Runtime grants for ygg_app
GRANT SELECT, INSERT, UPDATE, DELETE ON
  core.report_definitions,
  core.report_runs
TO ygg_app;
