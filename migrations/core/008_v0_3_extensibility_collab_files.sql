-- 008_v0_3_extensibility_collab_files.sql
-- Yggdrasil Engine v0.3 Batch 2 schema extensions (ERD_V0_3.md):
-- - Expand-only (K3) additive columns on core.files (scan_status, scanned_at, thumbnail_object_key)
-- - 5 new tables: core.custom_field_definitions, core.bulk_jobs, core.entity_comments,
--   core.entity_attachments, core.entity_activities
-- - Fail-closed ENABLE + FORCE ROW LEVEL SECURITY, composite FKs, explicit FK indexes,
--   touch/audit triggers, v0.3 Batch 2 permission catalog codes, and ygg_app grants.

-- 1. Additive expansion on core.files (K13 File Processing Pipeline)
ALTER TABLE core.files
  ADD COLUMN IF NOT EXISTS scan_status TEXT NOT NULL DEFAULT 'pending'
    CHECK (scan_status IN ('pending', 'clean', 'quarantined', 'skipped')),
  ADD COLUMN IF NOT EXISTS scanned_at TIMESTAMPTZ,
  ADD COLUMN IF NOT EXISTS thumbnail_object_key TEXT;

CREATE INDEX IF NOT EXISTS idx_files_tenant_scan_status
  ON core.files (tenant_id, scan_status)
  WHERE deleted_at IS NULL;

-- 2. Custom Field Definitions (#15)
CREATE TABLE core.custom_field_definitions (
  id UUID PRIMARY KEY DEFAULT core.uuidv7(),
  tenant_id UUID NOT NULL REFERENCES core.tenants(id) ON DELETE RESTRICT,
  entity_type TEXT NOT NULL,
  field_key TEXT NOT NULL,
  label TEXT NOT NULL,
  i18n_key TEXT,
  field_type TEXT NOT NULL CHECK (field_type IN ('text', 'number', 'decimal', 'bool', 'date', 'select', 'json')),
  options_json JSONB NOT NULL DEFAULT '{}'::jsonb,
  is_required BOOLEAN NOT NULL DEFAULT false,
  display_order INT NOT NULL DEFAULT 0,
  is_active BOOLEAN NOT NULL DEFAULT true,
  version BIGINT NOT NULL DEFAULT 1,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  created_by UUID,
  updated_by UUID,
  deleted_at TIMESTAMPTZ,
  CONSTRAINT uq_custom_field_definitions_tenant_id UNIQUE (tenant_id, id)
);

CREATE UNIQUE INDEX uq_custom_field_defs_tenant_entity_key_active
  ON core.custom_field_definitions (tenant_id, lower(entity_type), lower(field_key))
  WHERE deleted_at IS NULL;
CREATE INDEX idx_custom_field_defs_tenant_entity_active
  ON core.custom_field_definitions (tenant_id, entity_type, is_active, display_order)
  WHERE deleted_at IS NULL;

CREATE TRIGGER trg_custom_field_definitions_touch
  BEFORE UPDATE ON core.custom_field_definitions
  FOR EACH ROW EXECUTE FUNCTION core.touch_version_and_updated_at();

CREATE TRIGGER audit_core_custom_field_definitions
  AFTER INSERT OR UPDATE OR DELETE ON core.custom_field_definitions
  FOR EACH ROW EXECUTE FUNCTION core.audit_trigger_func();

-- 3. Bulk Import / Export Jobs (#16)
CREATE TABLE core.bulk_jobs (
  id UUID PRIMARY KEY DEFAULT core.uuidv7(),
  tenant_id UUID NOT NULL REFERENCES core.tenants(id) ON DELETE RESTRICT,
  job_kind TEXT NOT NULL CHECK (job_kind IN ('import', 'export')),
  entity_type TEXT NOT NULL,
  format TEXT NOT NULL CHECK (format IN ('csv', 'xlsx', 'json')),
  source_file_id UUID,
  result_file_id UUID,
  dry_run BOOLEAN NOT NULL DEFAULT false,
  status TEXT NOT NULL DEFAULT 'queued' CHECK (status IN ('queued', 'running', 'completed', 'completed_with_errors', 'failed')),
  total_rows INT NOT NULL DEFAULT 0 CHECK (total_rows >= 0),
  processed_rows INT NOT NULL DEFAULT 0 CHECK (processed_rows >= 0),
  success_rows INT NOT NULL DEFAULT 0 CHECK (success_rows >= 0),
  error_rows INT NOT NULL DEFAULT 0 CHECK (error_rows >= 0),
  error_summary_json JSONB NOT NULL DEFAULT '[]'::jsonb,
  trace_id TEXT,
  version BIGINT NOT NULL DEFAULT 1,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  created_by UUID,
  deleted_at TIMESTAMPTZ,
  CONSTRAINT uq_bulk_jobs_tenant_id UNIQUE (tenant_id, id),
  CONSTRAINT fk_bulk_jobs_source_file FOREIGN KEY (tenant_id, source_file_id)
    REFERENCES core.files(tenant_id, id) ON DELETE RESTRICT,
  CONSTRAINT fk_bulk_jobs_result_file FOREIGN KEY (tenant_id, result_file_id)
    REFERENCES core.files(tenant_id, id) ON DELETE RESTRICT
);

CREATE INDEX idx_bulk_jobs_tenant_created
  ON core.bulk_jobs (tenant_id, created_at DESC)
  WHERE deleted_at IS NULL;
CREATE INDEX idx_bulk_jobs_tenant_source_file
  ON core.bulk_jobs (tenant_id, source_file_id);
CREATE INDEX idx_bulk_jobs_tenant_result_file
  ON core.bulk_jobs (tenant_id, result_file_id);
CREATE INDEX idx_bulk_jobs_tenant_status
  ON core.bulk_jobs (tenant_id, status)
  WHERE deleted_at IS NULL;

CREATE TRIGGER trg_bulk_jobs_touch
  BEFORE UPDATE ON core.bulk_jobs
  FOR EACH ROW EXECUTE FUNCTION core.touch_version_and_updated_at();

-- 4. Generic Entity Comments (K11)
CREATE TABLE core.entity_comments (
  id UUID PRIMARY KEY DEFAULT core.uuidv7(),
  tenant_id UUID NOT NULL REFERENCES core.tenants(id) ON DELETE RESTRICT,
  entity_type TEXT NOT NULL,
  entity_id UUID NOT NULL,
  parent_comment_id UUID,
  author_membership_id UUID NOT NULL,
  body TEXT NOT NULL,
  is_internal BOOLEAN NOT NULL DEFAULT false,
  version BIGINT NOT NULL DEFAULT 1,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  created_by UUID,
  updated_by UUID,
  deleted_at TIMESTAMPTZ,
  CONSTRAINT uq_entity_comments_tenant_id UNIQUE (tenant_id, id),
  CONSTRAINT fk_entity_comments_parent FOREIGN KEY (tenant_id, parent_comment_id)
    REFERENCES core.entity_comments(tenant_id, id) ON DELETE RESTRICT,
  CONSTRAINT fk_entity_comments_author FOREIGN KEY (tenant_id, author_membership_id)
    REFERENCES core.tenant_memberships(tenant_id, id) ON DELETE RESTRICT
);

CREATE INDEX idx_entity_comments_tenant_entity_created
  ON core.entity_comments (tenant_id, entity_type, entity_id, created_at)
  WHERE deleted_at IS NULL;
CREATE INDEX idx_entity_comments_tenant_parent
  ON core.entity_comments (tenant_id, parent_comment_id);
CREATE INDEX idx_entity_comments_tenant_author
  ON core.entity_comments (tenant_id, author_membership_id);

CREATE TRIGGER trg_entity_comments_touch
  BEFORE UPDATE ON core.entity_comments
  FOR EACH ROW EXECUTE FUNCTION core.touch_version_and_updated_at();

CREATE TRIGGER audit_core_entity_comments
  AFTER INSERT OR UPDATE OR DELETE ON core.entity_comments
  FOR EACH ROW EXECUTE FUNCTION core.audit_trigger_func();

-- 5. Generic Entity Attachments (K11)
CREATE TABLE core.entity_attachments (
  id UUID PRIMARY KEY DEFAULT core.uuidv7(),
  tenant_id UUID NOT NULL REFERENCES core.tenants(id) ON DELETE RESTRICT,
  entity_type TEXT NOT NULL,
  entity_id UUID NOT NULL,
  file_id UUID NOT NULL,
  uploaded_by_membership_id UUID NOT NULL,
  version BIGINT NOT NULL DEFAULT 1,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  created_by UUID,
  updated_by UUID,
  deleted_at TIMESTAMPTZ,
  CONSTRAINT uq_entity_attachments_tenant_id UNIQUE (tenant_id, id),
  CONSTRAINT fk_entity_attachments_file FOREIGN KEY (tenant_id, file_id)
    REFERENCES core.files(tenant_id, id) ON DELETE RESTRICT,
  CONSTRAINT fk_entity_attachments_uploader FOREIGN KEY (tenant_id, uploaded_by_membership_id)
    REFERENCES core.tenant_memberships(tenant_id, id) ON DELETE RESTRICT
);

CREATE UNIQUE INDEX uq_entity_attachments_active
  ON core.entity_attachments (tenant_id, entity_type, entity_id, file_id)
  WHERE deleted_at IS NULL;
CREATE INDEX idx_entity_attachments_tenant_entity
  ON core.entity_attachments (tenant_id, entity_type, entity_id, created_at)
  WHERE deleted_at IS NULL;
CREATE INDEX idx_entity_attachments_tenant_file
  ON core.entity_attachments (tenant_id, file_id);
CREATE INDEX idx_entity_attachments_tenant_uploader
  ON core.entity_attachments (tenant_id, uploaded_by_membership_id);

CREATE TRIGGER trg_entity_attachments_touch
  BEFORE UPDATE ON core.entity_attachments
  FOR EACH ROW EXECUTE FUNCTION core.touch_version_and_updated_at();

-- 6. Generic Entity Activities Timeline (K11)
CREATE TABLE core.entity_activities (
  id UUID PRIMARY KEY DEFAULT core.uuidv7(),
  tenant_id UUID NOT NULL REFERENCES core.tenants(id) ON DELETE RESTRICT,
  entity_type TEXT NOT NULL,
  entity_id UUID NOT NULL,
  actor_membership_id UUID,
  activity_type TEXT NOT NULL CHECK (activity_type IN ('created', 'updated', 'transition', 'comment', 'attachment')),
  summary TEXT NOT NULL,
  metadata_json JSONB NOT NULL DEFAULT '{}'::jsonb,
  trace_id TEXT,
  version BIGINT NOT NULL DEFAULT 1,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  deleted_at TIMESTAMPTZ,
  CONSTRAINT uq_entity_activities_tenant_id UNIQUE (tenant_id, id),
  CONSTRAINT fk_entity_activities_actor FOREIGN KEY (tenant_id, actor_membership_id)
    REFERENCES core.tenant_memberships(tenant_id, id) ON DELETE RESTRICT
);

CREATE INDEX idx_entity_activities_tenant_entity_created_desc
  ON core.entity_activities (tenant_id, entity_type, entity_id, created_at DESC)
  WHERE deleted_at IS NULL;
CREATE INDEX idx_entity_activities_tenant_actor
  ON core.entity_activities (tenant_id, actor_membership_id);

CREATE TRIGGER trg_entity_activities_touch
  BEFORE UPDATE ON core.entity_activities
  FOR EACH ROW EXECUTE FUNCTION core.touch_version_and_updated_at();

-- 7. Fail-closed ENABLE + FORCE ROW LEVEL SECURITY
ALTER TABLE core.custom_field_definitions ENABLE ROW LEVEL SECURITY;
ALTER TABLE core.custom_field_definitions FORCE ROW LEVEL SECURITY;

ALTER TABLE core.bulk_jobs ENABLE ROW LEVEL SECURITY;
ALTER TABLE core.bulk_jobs FORCE ROW LEVEL SECURITY;

ALTER TABLE core.entity_comments ENABLE ROW LEVEL SECURITY;
ALTER TABLE core.entity_comments FORCE ROW LEVEL SECURITY;

ALTER TABLE core.entity_attachments ENABLE ROW LEVEL SECURITY;
ALTER TABLE core.entity_attachments FORCE ROW LEVEL SECURITY;

ALTER TABLE core.entity_activities ENABLE ROW LEVEL SECURITY;
ALTER TABLE core.entity_activities FORCE ROW LEVEL SECURITY;

CREATE POLICY tenant_isolation ON core.custom_field_definitions
  FOR ALL
  USING (tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid)
  WITH CHECK (tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid);

CREATE POLICY tenant_isolation ON core.bulk_jobs
  FOR ALL
  USING (tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid)
  WITH CHECK (tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid);

CREATE POLICY tenant_isolation ON core.entity_comments
  FOR ALL
  USING (tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid)
  WITH CHECK (tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid);

CREATE POLICY tenant_isolation ON core.entity_attachments
  FOR ALL
  USING (tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid)
  WITH CHECK (tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid);

CREATE POLICY tenant_isolation ON core.entity_activities
  FOR ALL
  USING (tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid)
  WITH CHECK (tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid);

-- 8. Seed v0.3 Batch 2 permission catalog codes
INSERT INTO core.permissions (code, module, resource, action, description)
VALUES
  ('core.customfield.read', 'customfield', 'definition', 'read', 'Inspect dynamic custom field definitions and entity UI field schemas'),
  ('core.customfield.manage', 'customfield', 'definition', 'manage', 'Create, update, and delete dynamic custom field definitions'),
  ('core.bulkio.read', 'bulkio', 'job', 'read', 'View bulk import and export job status and row error reports'),
  ('core.bulkio.manage', 'bulkio', 'job', 'manage', 'Start asynchronous bulk import and export jobs'),
  ('core.collab.read', 'collab', 'entity', 'read', 'View entity comments, attachments, and activity timelines'),
  ('core.collab.write', 'collab', 'entity', 'write', 'Post entity comments, attach files, and remove own comments'),
  ('core.collab.delete', 'collab', 'entity', 'delete', 'Moderate and delete any comment or attachment in tenant')
ON CONFLICT (code) DO NOTHING;

-- 9. Runtime grants for ygg_app
GRANT SELECT, INSERT, UPDATE, DELETE ON
  core.custom_field_definitions,
  core.bulk_jobs,
  core.entity_comments,
  core.entity_attachments,
  core.entity_activities
TO ygg_app;
