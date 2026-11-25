-- 005_v0_2_operational_tables.sql
-- Yggdrasil Engine v0.2 schema extensions (ERD_V0_2.md):
-- - Expand-only (K3) additive columns on core.sessions and core.audit_logs
-- - Updated core.audit_trigger_func() with app.actor_user_id and Vault secret redaction
-- - 9 new operational tables in core.* with composite FKs, explicit FK indexes, and FORCE RLS

-- 1. Additive expansion on v0.1 tables (K3 expand/contract)
ALTER TABLE core.sessions
  ADD COLUMN IF NOT EXISTS active_org_unit_id UUID,
  ADD COLUMN IF NOT EXISTS impersonated_by_user_id UUID REFERENCES core.users(id) ON DELETE RESTRICT,
  ADD COLUMN IF NOT EXISTS impersonation_reason TEXT,
  ADD COLUMN IF NOT EXISTS impersonation_expires_at TIMESTAMPTZ;

CREATE INDEX IF NOT EXISTS idx_sessions_user_active
  ON core.sessions (user_id, revoked_at, expires_at);
CREATE INDEX IF NOT EXISTS idx_sessions_impersonated_by
  ON core.sessions (impersonated_by_user_id)
  WHERE impersonated_by_user_id IS NOT NULL;

ALTER TABLE core.audit_logs
  ADD COLUMN IF NOT EXISTS actor_user_id UUID;

CREATE INDEX IF NOT EXISTS idx_audit_logs_tenant_actor_created
  ON core.audit_logs (tenant_id, actor_user_id, created_at DESC)
  WHERE actor_user_id IS NOT NULL;

-- 2. Update core.audit_trigger_func():
-- - Preserves stripping credential hashes (password_hash, token_hash, etc.)
-- - Replaces Vault cryptographic columns with "[REDACTED]"
-- - Captures app.actor_user_id when impersonation (K9) is active
CREATE OR REPLACE FUNCTION core.audit_trigger_func()
RETURNS TRIGGER
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = core, pg_catalog
AS $$
DECLARE
  v_old JSONB;
  v_new JSONB;
  v_tenant_id UUID;
  v_user_id UUID;
  v_actor_user_id UUID;
  v_principal_type TEXT;
  v_trace_id TEXT;
  v_record_id UUID;
  v_key TEXT;
  c_stripped_keys CONSTANT TEXT[] := ARRAY[
    'password_hash',
    'token_hash',
    'refresh_token_hash',
    'csrf_token_hash',
    'key_hash'
  ];
  c_redacted_vault_keys CONSTANT TEXT[] := ARRAY[
    'ciphertext',
    'nonce',
    'encrypted_dek',
    'dek_nonce'
  ];
BEGIN
  IF TG_OP IN ('UPDATE', 'DELETE') THEN
    v_old := to_jsonb(OLD) - c_stripped_keys;
    FOREACH v_key IN ARRAY c_redacted_vault_keys LOOP
      IF v_old ? v_key THEN
        v_old := jsonb_set(v_old, ARRAY[v_key], to_jsonb('[REDACTED]'::text), false);
      END IF;
    END LOOP;
  END IF;

  IF TG_OP IN ('INSERT', 'UPDATE') THEN
    v_new := to_jsonb(NEW) - c_stripped_keys;
    FOREACH v_key IN ARRAY c_redacted_vault_keys LOOP
      IF v_new ? v_key THEN
        v_new := jsonb_set(v_new, ARRAY[v_key], to_jsonb('[REDACTED]'::text), false);
      END IF;
    END LOOP;
  END IF;

  v_tenant_id := COALESCE(
    NULLIF(
      CASE
        WHEN TG_OP = 'DELETE' THEN v_old->>'tenant_id'
        ELSE v_new->>'tenant_id'
      END,
      ''
    )::uuid,
    NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid
  );
  v_user_id := NULLIF(pg_catalog.current_setting('app.user_id', true), '')::uuid;
  v_actor_user_id := NULLIF(pg_catalog.current_setting('app.actor_user_id', true), '')::uuid;
  v_principal_type := COALESCE(
    NULLIF(pg_catalog.current_setting('app.principal_type', true), ''),
    'System'
  );
  v_trace_id := NULLIF(pg_catalog.current_setting('app.trace_id', true), '');
  v_record_id := COALESCE((v_new->>'id')::uuid, (v_old->>'id')::uuid);

  INSERT INTO core.audit_logs (
    tenant_id,
    user_id,
    actor_user_id,
    principal_type,
    trace_id,
    schema_name,
    table_name,
    record_id,
    action,
    old_data,
    new_data
  ) VALUES (
    v_tenant_id,
    v_user_id,
    v_actor_user_id,
    v_principal_type,
    v_trace_id,
    TG_TABLE_SCHEMA,
    TG_TABLE_NAME,
    v_record_id,
    TG_OP,
    v_old,
    v_new
  );

  RETURN COALESCE(NEW, OLD);
END;
$$;

ALTER FUNCTION core.audit_trigger_func() OWNER TO ygg_audit_writer;
REVOKE ALL ON FUNCTION core.audit_trigger_func() FROM PUBLIC;

-- 3. Dynamic Config & Feature Flags (#11)
CREATE TABLE core.dynamic_configs (
  id UUID PRIMARY KEY DEFAULT core.uuidv7(),
  tenant_id UUID REFERENCES core.tenants(id) ON DELETE RESTRICT,
  org_unit_id UUID,
  config_key TEXT NOT NULL CHECK (config_key ~ '^[a-z0-9][a-z0-9._-]{0,127}$'),
  value_type TEXT NOT NULL CHECK (value_type IN ('bool', 'int', 'string', 'json')),
  value_json JSONB NOT NULL,
  is_feature_flag BOOLEAN NOT NULL DEFAULT false,
  description TEXT,
  version BIGINT NOT NULL DEFAULT 1,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  created_by UUID,
  updated_by UUID,
  deleted_at TIMESTAMPTZ,
  CONSTRAINT chk_dynamic_configs_org_requires_tenant CHECK (org_unit_id IS NULL OR tenant_id IS NOT NULL),
  CONSTRAINT fk_dynamic_configs_org_unit FOREIGN KEY (tenant_id, org_unit_id)
    REFERENCES core.org_units(tenant_id, id) ON DELETE RESTRICT
);

CREATE UNIQUE INDEX uq_dynamic_configs_scope_key_active
  ON core.dynamic_configs (tenant_id, org_unit_id, config_key) NULLS NOT DISTINCT
  WHERE deleted_at IS NULL;
CREATE INDEX idx_dynamic_configs_tenant_org_unit
  ON core.dynamic_configs (tenant_id, org_unit_id);
CREATE INDEX idx_dynamic_configs_key_active
  ON core.dynamic_configs (config_key)
  WHERE deleted_at IS NULL;

CREATE TRIGGER trg_dynamic_configs_touch
  BEFORE UPDATE ON core.dynamic_configs
  FOR EACH ROW EXECUTE FUNCTION core.touch_version_and_updated_at();

CREATE TRIGGER audit_core_dynamic_configs
  AFTER INSERT OR UPDATE OR DELETE ON core.dynamic_configs
  FOR EACH ROW EXECUTE FUNCTION core.audit_trigger_func();

-- 4. Secret Vault (#11)
CREATE TABLE core.vault_secrets (
  id UUID PRIMARY KEY DEFAULT core.uuidv7(),
  tenant_id UUID NOT NULL REFERENCES core.tenants(id) ON DELETE RESTRICT,
  secret_key TEXT NOT NULL CHECK (secret_key ~ '^[a-z0-9][a-z0-9._:/-]{0,127}$'),
  ciphertext BYTEA NOT NULL,
  nonce BYTEA NOT NULL,
  encrypted_dek BYTEA NOT NULL,
  dek_nonce BYTEA NOT NULL,
  kek_version INT NOT NULL DEFAULT 1 CHECK (kek_version >= 1),
  description TEXT,
  version BIGINT NOT NULL DEFAULT 1,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  created_by UUID,
  updated_by UUID,
  deleted_at TIMESTAMPTZ
);

CREATE UNIQUE INDEX uq_vault_secrets_tenant_key_active
  ON core.vault_secrets (tenant_id, secret_key)
  WHERE deleted_at IS NULL;
CREATE INDEX idx_vault_secrets_tenant_kek_version
  ON core.vault_secrets (tenant_id, kek_version)
  WHERE deleted_at IS NULL;

CREATE TRIGGER trg_vault_secrets_touch
  BEFORE UPDATE ON core.vault_secrets
  FOR EACH ROW EXECUTE FUNCTION core.touch_version_and_updated_at();

CREATE TRIGGER audit_core_vault_secrets
  AFTER INSERT OR UPDATE OR DELETE ON core.vault_secrets
  FOR EACH ROW EXECUTE FUNCTION core.audit_trigger_func();

-- 5. Workflow Definitions (#7)
CREATE TABLE core.workflow_definitions (
  id UUID PRIMARY KEY DEFAULT core.uuidv7(),
  tenant_id UUID REFERENCES core.tenants(id) ON DELETE RESTRICT,
  workflow_key TEXT NOT NULL,
  entity_type TEXT NOT NULL,
  def_version INT NOT NULL CHECK (def_version >= 1),
  graph_json JSONB NOT NULL,
  checksum TEXT NOT NULL,
  is_active BOOLEAN NOT NULL DEFAULT true,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE UNIQUE INDEX uq_workflow_definitions_scope_ver
  ON core.workflow_definitions (tenant_id, workflow_key, def_version) NULLS NOT DISTINCT;
CREATE INDEX idx_workflow_definitions_lookup
  ON core.workflow_definitions (tenant_id, workflow_key, is_active);

CREATE TRIGGER audit_core_workflow_definitions
  AFTER INSERT OR UPDATE OR DELETE ON core.workflow_definitions
  FOR EACH ROW EXECUTE FUNCTION core.audit_trigger_func();

-- 6. Approval Policies (#7)
CREATE TABLE core.approval_policies (
  id UUID PRIMARY KEY DEFAULT core.uuidv7(),
  tenant_id UUID NOT NULL REFERENCES core.tenants(id) ON DELETE RESTRICT,
  org_unit_id UUID,
  workflow_key TEXT NOT NULL,
  transition_key TEXT NOT NULL,
  name TEXT NOT NULL,
  condition_json JSONB NOT NULL DEFAULT '{}'::jsonb,
  steps_json JSONB NOT NULL DEFAULT '[]'::jsonb,
  is_active BOOLEAN NOT NULL DEFAULT true,
  version BIGINT NOT NULL DEFAULT 1,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  created_by UUID,
  updated_by UUID,
  deleted_at TIMESTAMPTZ,
  CONSTRAINT uq_approval_policies_tenant_id UNIQUE (tenant_id, id),
  CONSTRAINT fk_approval_policies_org_unit FOREIGN KEY (tenant_id, org_unit_id)
    REFERENCES core.org_units(tenant_id, id) ON DELETE RESTRICT
);

CREATE INDEX idx_approval_policies_tenant_org_unit
  ON core.approval_policies (tenant_id, org_unit_id);
CREATE INDEX idx_approval_policies_lookup_active
  ON core.approval_policies (tenant_id, workflow_key, transition_key)
  WHERE deleted_at IS NULL AND is_active = true;

CREATE TRIGGER trg_approval_policies_touch
  BEFORE UPDATE ON core.approval_policies
  FOR EACH ROW EXECUTE FUNCTION core.touch_version_and_updated_at();

CREATE TRIGGER audit_core_approval_policies
  AFTER INSERT OR UPDATE OR DELETE ON core.approval_policies
  FOR EACH ROW EXECUTE FUNCTION core.audit_trigger_func();

-- 7. Workflow Instances (#7)
CREATE TABLE core.workflow_instances (
  id UUID PRIMARY KEY DEFAULT core.uuidv7(),
  tenant_id UUID NOT NULL REFERENCES core.tenants(id) ON DELETE RESTRICT,
  org_unit_id UUID,
  workflow_key TEXT NOT NULL,
  def_version INT NOT NULL CHECK (def_version >= 1),
  entity_type TEXT NOT NULL,
  entity_id UUID NOT NULL,
  current_state TEXT NOT NULL,
  status TEXT NOT NULL CHECK (status IN ('active', 'pending_approval', 'completed', 'cancelled')),
  current_step_order INT NOT NULL DEFAULT 0 CHECK (current_step_order >= 0),
  version BIGINT NOT NULL DEFAULT 1,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  created_by UUID,
  updated_by UUID,
  deleted_at TIMESTAMPTZ,
  CONSTRAINT uq_workflow_instances_tenant_id UNIQUE (tenant_id, id),
  CONSTRAINT fk_workflow_instances_org_unit FOREIGN KEY (tenant_id, org_unit_id)
    REFERENCES core.org_units(tenant_id, id) ON DELETE RESTRICT
);

CREATE UNIQUE INDEX uq_workflow_instances_tenant_entity_active
  ON core.workflow_instances (tenant_id, entity_type, entity_id)
  WHERE deleted_at IS NULL;
CREATE INDEX idx_workflow_instances_tenant_org_unit
  ON core.workflow_instances (tenant_id, org_unit_id);
CREATE INDEX idx_workflow_instances_workflow_status
  ON core.workflow_instances (tenant_id, workflow_key, status)
  WHERE deleted_at IS NULL;

CREATE TRIGGER trg_workflow_instances_touch
  BEFORE UPDATE ON core.workflow_instances
  FOR EACH ROW EXECUTE FUNCTION core.touch_version_and_updated_at();

CREATE TRIGGER audit_core_workflow_instances
  AFTER INSERT OR UPDATE OR DELETE ON core.workflow_instances
  FOR EACH ROW EXECUTE FUNCTION core.audit_trigger_func();

-- 8. Approval Tasks (#7)
CREATE TABLE core.approval_tasks (
  id UUID PRIMARY KEY DEFAULT core.uuidv7(),
  tenant_id UUID NOT NULL REFERENCES core.tenants(id) ON DELETE RESTRICT,
  instance_id UUID NOT NULL,
  policy_id UUID NOT NULL,
  step_order INT NOT NULL CHECK (step_order >= 1),
  required_role TEXT NOT NULL,
  assignee_membership_id UUID,
  decision TEXT NOT NULL DEFAULT 'pending' CHECK (decision IN ('pending', 'approved', 'rejected', 'skipped')),
  decided_by_membership_id UUID,
  comment TEXT,
  decided_at TIMESTAMPTZ,
  version BIGINT NOT NULL DEFAULT 1,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  deleted_at TIMESTAMPTZ,
  CONSTRAINT fk_approval_tasks_instance FOREIGN KEY (tenant_id, instance_id)
    REFERENCES core.workflow_instances(tenant_id, id) ON DELETE RESTRICT,
  CONSTRAINT fk_approval_tasks_policy FOREIGN KEY (tenant_id, policy_id)
    REFERENCES core.approval_policies(tenant_id, id) ON DELETE RESTRICT,
  CONSTRAINT fk_approval_tasks_assignee FOREIGN KEY (tenant_id, assignee_membership_id)
    REFERENCES core.tenant_memberships(tenant_id, id) ON DELETE RESTRICT,
  CONSTRAINT fk_approval_tasks_decided_by FOREIGN KEY (tenant_id, decided_by_membership_id)
    REFERENCES core.tenant_memberships(tenant_id, id) ON DELETE RESTRICT
);

CREATE INDEX idx_approval_tasks_tenant_instance
  ON core.approval_tasks (tenant_id, instance_id);
CREATE INDEX idx_approval_tasks_tenant_policy
  ON core.approval_tasks (tenant_id, policy_id);
CREATE INDEX idx_approval_tasks_tenant_assignee
  ON core.approval_tasks (tenant_id, assignee_membership_id)
  WHERE assignee_membership_id IS NOT NULL;
CREATE INDEX idx_approval_tasks_tenant_decided_by
  ON core.approval_tasks (tenant_id, decided_by_membership_id)
  WHERE decided_by_membership_id IS NOT NULL;
CREATE INDEX idx_approval_tasks_pending_queue
  ON core.approval_tasks (tenant_id, decision, required_role)
  WHERE deleted_at IS NULL;

CREATE TRIGGER trg_approval_tasks_touch
  BEFORE UPDATE ON core.approval_tasks
  FOR EACH ROW EXECUTE FUNCTION core.touch_version_and_updated_at();

CREATE TRIGGER audit_core_approval_tasks
  AFTER INSERT OR UPDATE OR DELETE ON core.approval_tasks
  FOR EACH ROW EXECUTE FUNCTION core.audit_trigger_func();

-- 9. Notification Templates (#8)
CREATE TABLE core.notification_templates (
  id UUID PRIMARY KEY DEFAULT core.uuidv7(),
  tenant_id UUID REFERENCES core.tenants(id) ON DELETE RESTRICT,
  template_key TEXT NOT NULL,
  channel TEXT NOT NULL CHECK (channel IN ('email', 'in_app', 'webhook')),
  locale TEXT NOT NULL DEFAULT 'id-ID',
  subject_tpl TEXT NOT NULL DEFAULT '',
  body_tpl TEXT NOT NULL,
  is_active BOOLEAN NOT NULL DEFAULT true,
  version BIGINT NOT NULL DEFAULT 1,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  created_by UUID,
  updated_by UUID,
  deleted_at TIMESTAMPTZ
);

CREATE UNIQUE INDEX uq_notification_templates_scope_active
  ON core.notification_templates (tenant_id, template_key, channel, locale) NULLS NOT DISTINCT
  WHERE deleted_at IS NULL;
CREATE INDEX idx_notification_templates_lookup
  ON core.notification_templates (tenant_id, template_key, is_active)
  WHERE deleted_at IS NULL;

CREATE TRIGGER trg_notification_templates_touch
  BEFORE UPDATE ON core.notification_templates
  FOR EACH ROW EXECUTE FUNCTION core.touch_version_and_updated_at();

CREATE TRIGGER audit_core_notification_templates
  AFTER INSERT OR UPDATE OR DELETE ON core.notification_templates
  FOR EACH ROW EXECUTE FUNCTION core.audit_trigger_func();

-- 10. Notifications (#8)
CREATE TABLE core.notifications (
  id UUID PRIMARY KEY DEFAULT core.uuidv7(),
  tenant_id UUID NOT NULL REFERENCES core.tenants(id) ON DELETE RESTRICT,
  recipient_membership_id UUID,
  recipient_address TEXT,
  channel TEXT NOT NULL CHECK (channel IN ('email', 'in_app', 'webhook')),
  template_key TEXT,
  title TEXT NOT NULL,
  body TEXT NOT NULL,
  payload_json JSONB NOT NULL DEFAULT '{}'::jsonb,
  status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'sent', 'failed', 'read')),
  read_at TIMESTAMPTZ,
  error_message TEXT,
  trace_id TEXT NOT NULL DEFAULT '',
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  CONSTRAINT fk_notifications_recipient FOREIGN KEY (tenant_id, recipient_membership_id)
    REFERENCES core.tenant_memberships(tenant_id, id) ON DELETE RESTRICT
);

CREATE INDEX idx_notifications_inbox
  ON core.notifications (tenant_id, recipient_membership_id, status, created_at DESC);
CREATE INDEX idx_notifications_tenant_created
  ON core.notifications (tenant_id, created_at DESC);

-- 11. Cluster Leases (K4 — system-level HA coordination, no RLS/audit)
CREATE TABLE core.cluster_leases (
  lease_key TEXT PRIMARY KEY,
  holder_id TEXT NOT NULL,
  fencing_token BIGINT NOT NULL DEFAULT 1 CHECK (fencing_token >= 1),
  acquired_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  expires_at TIMESTAMPTZ NOT NULL
);

CREATE INDEX idx_cluster_leases_expires_at
  ON core.cluster_leases (expires_at);

-- 12. Row-Level Security (ENABLE + FORCE) for all v0.2 tenant-scoped tables
ALTER TABLE core.dynamic_configs ENABLE ROW LEVEL SECURITY;
ALTER TABLE core.dynamic_configs FORCE ROW LEVEL SECURITY;

ALTER TABLE core.vault_secrets ENABLE ROW LEVEL SECURITY;
ALTER TABLE core.vault_secrets FORCE ROW LEVEL SECURITY;

ALTER TABLE core.workflow_definitions ENABLE ROW LEVEL SECURITY;
ALTER TABLE core.workflow_definitions FORCE ROW LEVEL SECURITY;

ALTER TABLE core.approval_policies ENABLE ROW LEVEL SECURITY;
ALTER TABLE core.approval_policies FORCE ROW LEVEL SECURITY;

ALTER TABLE core.workflow_instances ENABLE ROW LEVEL SECURITY;
ALTER TABLE core.workflow_instances FORCE ROW LEVEL SECURITY;

ALTER TABLE core.approval_tasks ENABLE ROW LEVEL SECURITY;
ALTER TABLE core.approval_tasks FORCE ROW LEVEL SECURITY;

ALTER TABLE core.notification_templates ENABLE ROW LEVEL SECURITY;
ALTER TABLE core.notification_templates FORCE ROW LEVEL SECURITY;

ALTER TABLE core.notifications ENABLE ROW LEVEL SECURITY;
ALTER TABLE core.notifications FORCE ROW LEVEL SECURITY;

-- Policies for tables supporting read-only global defaults (tenant_id IS NULL) + tenant/System writes
CREATE POLICY dynamic_configs_read ON core.dynamic_configs
  FOR SELECT
  USING (
    tenant_id IS NULL
    OR tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid
  );

CREATE POLICY dynamic_configs_write ON core.dynamic_configs
  FOR ALL
  USING (
    tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid
    OR (
      tenant_id IS NULL
      AND pg_catalog.current_setting('app.principal_type', true) = 'System'
      AND NULLIF(pg_catalog.current_setting('app.tenant_id', true), '') IS NULL
    )
  )
  WITH CHECK (
    tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid
    OR (
      tenant_id IS NULL
      AND pg_catalog.current_setting('app.principal_type', true) = 'System'
      AND NULLIF(pg_catalog.current_setting('app.tenant_id', true), '') IS NULL
    )
  );

CREATE POLICY workflow_definitions_read ON core.workflow_definitions
  FOR SELECT
  USING (
    tenant_id IS NULL
    OR tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid
  );

CREATE POLICY workflow_definitions_write ON core.workflow_definitions
  FOR ALL
  USING (
    tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid
    OR (
      tenant_id IS NULL
      AND pg_catalog.current_setting('app.principal_type', true) = 'System'
      AND NULLIF(pg_catalog.current_setting('app.tenant_id', true), '') IS NULL
    )
  )
  WITH CHECK (
    tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid
    OR (
      tenant_id IS NULL
      AND pg_catalog.current_setting('app.principal_type', true) = 'System'
      AND NULLIF(pg_catalog.current_setting('app.tenant_id', true), '') IS NULL
    )
  );

CREATE POLICY notification_templates_read ON core.notification_templates
  FOR SELECT
  USING (
    tenant_id IS NULL
    OR tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid
  );

CREATE POLICY notification_templates_write ON core.notification_templates
  FOR ALL
  USING (
    tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid
    OR (
      tenant_id IS NULL
      AND pg_catalog.current_setting('app.principal_type', true) = 'System'
      AND NULLIF(pg_catalog.current_setting('app.tenant_id', true), '') IS NULL
    )
  )
  WITH CHECK (
    tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid
    OR (
      tenant_id IS NULL
      AND pg_catalog.current_setting('app.principal_type', true) = 'System'
      AND NULLIF(pg_catalog.current_setting('app.tenant_id', true), '') IS NULL
    )
  );

-- Strict tenant isolation policies
CREATE POLICY tenant_isolation ON core.vault_secrets
  FOR ALL
  USING (tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid)
  WITH CHECK (tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid);

CREATE POLICY tenant_isolation ON core.approval_policies
  FOR ALL
  USING (tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid)
  WITH CHECK (tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid);

CREATE POLICY tenant_isolation ON core.workflow_instances
  FOR ALL
  USING (tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid)
  WITH CHECK (tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid);

CREATE POLICY tenant_isolation ON core.approval_tasks
  FOR ALL
  USING (tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid)
  WITH CHECK (tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid);

CREATE POLICY tenant_isolation ON core.notifications
  FOR ALL
  USING (tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid)
  WITH CHECK (tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid);

-- 13. Runtime grants for ygg_app
GRANT SELECT, INSERT, UPDATE, DELETE ON
  core.dynamic_configs,
  core.vault_secrets,
  core.workflow_definitions,
  core.approval_policies,
  core.workflow_instances,
  core.approval_tasks,
  core.notification_templates,
  core.notifications,
  core.cluster_leases
TO ygg_app;
