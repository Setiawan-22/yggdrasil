-- Yggdrasil Engine v0.4 — K6 Privacy & UU PDP Schema (Expand-only)
-- - Extends core.audit_trigger_func() redaction list for PII DEKs & module secrets
-- - Adds core.pii_key_rings, core.data_retention_policies, core.erasure_requests
-- - Enforces UUIDv7, ENABLE + FORCE ROW LEVEL SECURITY, audit triggers & ygg_app grants

-- 1. Extend core.audit_trigger_func() redaction list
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
    'dek_nonce',
    'signing_secret',
    'signing_secret_ciphertext',
    'wrapped_dek_ciphertext',
    'auth_secret_ciphertext'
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

-- 2. PII Subject Key Rings (Crypto-Shredding)
CREATE TABLE core.pii_key_rings (
  id UUID PRIMARY KEY DEFAULT core.uuidv7(),
  tenant_id UUID NOT NULL REFERENCES core.tenants(id) ON DELETE RESTRICT,
  subject_type TEXT NOT NULL,
  subject_id UUID NOT NULL,
  key_version INT NOT NULL DEFAULT 1 CHECK (key_version >= 1),
  wrapped_dek_ciphertext BYTEA NOT NULL,
  dek_nonce BYTEA NOT NULL,
  shredded_at TIMESTAMPTZ,
  version BIGINT NOT NULL DEFAULT 1,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  deleted_at TIMESTAMPTZ,
  CONSTRAINT uq_pii_key_rings_tenant_id UNIQUE (tenant_id, id)
);

CREATE UNIQUE INDEX uq_pii_key_rings_subject_active
  ON core.pii_key_rings (tenant_id, subject_type, subject_id)
  WHERE deleted_at IS NULL;
CREATE INDEX idx_pii_key_rings_tenant_id
  ON core.pii_key_rings (tenant_id);

CREATE TRIGGER trg_pii_key_rings_touch
  BEFORE UPDATE ON core.pii_key_rings
  FOR EACH ROW EXECUTE FUNCTION core.touch_version_and_updated_at();

CREATE TRIGGER audit_core_pii_key_rings
  AFTER INSERT OR UPDATE OR DELETE ON core.pii_key_rings
  FOR EACH ROW EXECUTE FUNCTION core.audit_trigger_func();

-- 3. Data Retention Policies
CREATE TABLE core.data_retention_policies (
  id UUID PRIMARY KEY DEFAULT core.uuidv7(),
  tenant_id UUID NOT NULL REFERENCES core.tenants(id) ON DELETE RESTRICT,
  entity_type TEXT NOT NULL,
  retention_days INT NOT NULL CHECK (retention_days >= 1),
  action TEXT NOT NULL CHECK (action IN ('anonymize', 'soft_delete', 'purge', 'crypto_shred')),
  is_active BOOLEAN NOT NULL DEFAULT true,
  version BIGINT NOT NULL DEFAULT 1,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  deleted_at TIMESTAMPTZ,
  CONSTRAINT uq_data_retention_policies_tenant_id UNIQUE (tenant_id, id)
);

CREATE UNIQUE INDEX uq_data_retention_policies_entity_active
  ON core.data_retention_policies (tenant_id, entity_type)
  WHERE deleted_at IS NULL;
CREATE INDEX idx_data_retention_policies_tenant_id
  ON core.data_retention_policies (tenant_id);

CREATE TRIGGER trg_data_retention_policies_touch
  BEFORE UPDATE ON core.data_retention_policies
  FOR EACH ROW EXECUTE FUNCTION core.touch_version_and_updated_at();

CREATE TRIGGER audit_core_data_retention_policies
  AFTER INSERT OR UPDATE OR DELETE ON core.data_retention_policies
  FOR EACH ROW EXECUTE FUNCTION core.audit_trigger_func();

-- 4. UU PDP Erasure Requests
CREATE TABLE core.erasure_requests (
  id UUID PRIMARY KEY DEFAULT core.uuidv7(),
  tenant_id UUID NOT NULL REFERENCES core.tenants(id) ON DELETE RESTRICT,
  subject_type TEXT NOT NULL,
  subject_id UUID NOT NULL,
  reason TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'approved', 'processing', 'completed', 'rejected')),
  requested_by UUID,
  approved_by UUID,
  completed_at TIMESTAMPTZ,
  error_message TEXT,
  version BIGINT NOT NULL DEFAULT 1,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  deleted_at TIMESTAMPTZ,
  CONSTRAINT uq_erasure_requests_tenant_id UNIQUE (tenant_id, id)
);

CREATE INDEX idx_erasure_requests_tenant_status
  ON core.erasure_requests (tenant_id, status, created_at DESC)
  WHERE deleted_at IS NULL;
CREATE INDEX idx_erasure_requests_tenant_subject
  ON core.erasure_requests (tenant_id, subject_type, subject_id)
  WHERE deleted_at IS NULL;

CREATE TRIGGER trg_erasure_requests_touch
  BEFORE UPDATE ON core.erasure_requests
  FOR EACH ROW EXECUTE FUNCTION core.touch_version_and_updated_at();

CREATE TRIGGER audit_core_erasure_requests
  AFTER INSERT OR UPDATE OR DELETE ON core.erasure_requests
  FOR EACH ROW EXECUTE FUNCTION core.audit_trigger_func();

-- 5. Fail-closed ENABLE + FORCE ROW LEVEL SECURITY
ALTER TABLE core.pii_key_rings ENABLE ROW LEVEL SECURITY;
ALTER TABLE core.pii_key_rings FORCE ROW LEVEL SECURITY;

ALTER TABLE core.data_retention_policies ENABLE ROW LEVEL SECURITY;
ALTER TABLE core.data_retention_policies FORCE ROW LEVEL SECURITY;

ALTER TABLE core.erasure_requests ENABLE ROW LEVEL SECURITY;
ALTER TABLE core.erasure_requests FORCE ROW LEVEL SECURITY;

CREATE POLICY tenant_isolation ON core.pii_key_rings
  FOR ALL
  USING (tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid)
  WITH CHECK (tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid);

CREATE POLICY tenant_isolation ON core.data_retention_policies
  FOR ALL
  USING (tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid)
  WITH CHECK (tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid);

CREATE POLICY tenant_isolation ON core.erasure_requests
  FOR ALL
  USING (tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid)
  WITH CHECK (tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid);

-- 6. Seed v0.4 Privacy Permissions
INSERT INTO core.permissions (code, module, resource, action, description)
VALUES
  ('core.privacy.read', 'privacy', 'policy', 'read', 'Inspect data retention policies and UU PDP erasure requests'),
  ('core.privacy.manage', 'privacy', 'policy', 'manage', 'Manage retention policies, approve erasure requests, and execute crypto-shredding')
ON CONFLICT (code) DO NOTHING;

-- 7. Runtime grants for ygg_app
GRANT SELECT, INSERT, UPDATE, DELETE ON
  core.pii_key_rings,
  core.data_retention_policies,
  core.erasure_requests
TO ygg_app;
