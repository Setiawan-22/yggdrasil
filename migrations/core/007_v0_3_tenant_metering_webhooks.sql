-- 007_v0_3_tenant_metering_webhooks.sql
-- Yggdrasil Engine v0.3 Batch 1 schema extensions (ERD_V0_3.md):
-- - Expand-only (K3) additive lifecycle columns on core.tenants
-- - Composite tenant-safe FK target on core.vault_secrets
-- - Updated core.audit_trigger_func() redacting webhook signing secret fields
-- - 4 new tables: core.tenant_quotas, core.tenant_usage_metrics, core.webhook_endpoints, core.webhook_deliveries
-- - Fail-closed ENABLE + FORCE ROW LEVEL SECURITY, explicit FK indexes, and v0.3 permission codes

-- 1. Additive expansion on core.tenants (K5 Tenant Lifecycle)
ALTER TABLE core.tenants
  ADD COLUMN IF NOT EXISTS suspended_at TIMESTAMPTZ,
  ADD COLUMN IF NOT EXISTS suspension_reason TEXT,
  ADD COLUMN IF NOT EXISTS purge_scheduled_at TIMESTAMPTZ;

CREATE INDEX IF NOT EXISTS idx_tenants_status_purge
  ON core.tenants (status, purge_scheduled_at)
  WHERE deleted_at IS NULL;

-- Enable tenant-scoped composite FK (tenant_id, id) from core.webhook_endpoints -> core.vault_secrets
ALTER TABLE core.vault_secrets
  ADD CONSTRAINT uq_vault_secrets_tenant_id UNIQUE (tenant_id, id);

-- 2. Extend core.audit_trigger_func() redaction list for webhook signing secrets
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
    'signing_secret_ciphertext'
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

-- 3. Tenant Quotas (K8)
CREATE TABLE core.tenant_quotas (
  id UUID PRIMARY KEY DEFAULT core.uuidv7(),
  tenant_id UUID NOT NULL REFERENCES core.tenants(id) ON DELETE RESTRICT,
  metric_key TEXT NOT NULL CHECK (metric_key IN ('api_requests', 'storage_bytes', 'active_users', 'jobs_enqueued', 'webhook_deliveries')),
  soft_limit BIGINT NOT NULL DEFAULT 0 CHECK (soft_limit >= 0),
  hard_limit BIGINT NOT NULL DEFAULT 0 CHECK (hard_limit >= soft_limit),
  period TEXT NOT NULL DEFAULT 'monthly' CHECK (period IN ('monthly', 'total')),
  version BIGINT NOT NULL DEFAULT 1,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  created_by UUID,
  updated_by UUID,
  deleted_at TIMESTAMPTZ,
  CONSTRAINT uq_tenant_quotas_tenant_id UNIQUE (tenant_id, id)
);

CREATE UNIQUE INDEX uq_tenant_quotas_tenant_metric_active
  ON core.tenant_quotas (tenant_id, metric_key)
  WHERE deleted_at IS NULL;
CREATE INDEX idx_tenant_quotas_tenant_id
  ON core.tenant_quotas (tenant_id);

CREATE TRIGGER trg_tenant_quotas_touch
  BEFORE UPDATE ON core.tenant_quotas
  FOR EACH ROW EXECUTE FUNCTION core.touch_version_and_updated_at();

CREATE TRIGGER audit_core_tenant_quotas
  AFTER INSERT OR UPDATE OR DELETE ON core.tenant_quotas
  FOR EACH ROW EXECUTE FUNCTION core.audit_trigger_func();

-- 4. Tenant Usage Metrics (K8)
CREATE TABLE core.tenant_usage_metrics (
  id UUID PRIMARY KEY DEFAULT core.uuidv7(),
  tenant_id UUID NOT NULL REFERENCES core.tenants(id) ON DELETE RESTRICT,
  metric_key TEXT NOT NULL CHECK (metric_key IN ('api_requests', 'storage_bytes', 'active_users', 'jobs_enqueued', 'webhook_deliveries')),
  period_key TEXT NOT NULL CHECK (period_key ~ '^(total|[0-9]{4}-[0-9]{2})$'),
  current_value BIGINT NOT NULL DEFAULT 0 CHECK (current_value >= 0),
  version BIGINT NOT NULL DEFAULT 1,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  deleted_at TIMESTAMPTZ,
  CONSTRAINT uq_tenant_usage_metrics_tenant_id UNIQUE (tenant_id, id)
);

CREATE UNIQUE INDEX uq_tenant_usage_metrics_tenant_metric_period
  ON core.tenant_usage_metrics (tenant_id, metric_key, period_key);
CREATE INDEX idx_tenant_usage_metrics_tenant_period
  ON core.tenant_usage_metrics (tenant_id, period_key);

CREATE TRIGGER trg_tenant_usage_metrics_touch
  BEFORE UPDATE ON core.tenant_usage_metrics
  FOR EACH ROW EXECUTE FUNCTION core.touch_version_and_updated_at();

-- 5. Outbound Webhook Endpoints (#14)
CREATE TABLE core.webhook_endpoints (
  id UUID PRIMARY KEY DEFAULT core.uuidv7(),
  tenant_id UUID NOT NULL REFERENCES core.tenants(id) ON DELETE RESTRICT,
  name TEXT NOT NULL,
  target_url TEXT NOT NULL CHECK (target_url ~ '^https?://'),
  event_topics TEXT[] NOT NULL DEFAULT '{}',
  signing_secret_id UUID NOT NULL,
  is_active BOOLEAN NOT NULL DEFAULT true,
  timeout_ms INT NOT NULL DEFAULT 5000 CHECK (timeout_ms BETWEEN 500 AND 30000),
  max_retries INT NOT NULL DEFAULT 5 CHECK (max_retries BETWEEN 0 AND 15),
  version BIGINT NOT NULL DEFAULT 1,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  created_by UUID,
  updated_by UUID,
  deleted_at TIMESTAMPTZ,
  CONSTRAINT uq_webhook_endpoints_tenant_id UNIQUE (tenant_id, id),
  CONSTRAINT fk_webhook_endpoints_signing_secret FOREIGN KEY (tenant_id, signing_secret_id)
    REFERENCES core.vault_secrets(tenant_id, id) ON DELETE RESTRICT
);

CREATE UNIQUE INDEX uq_webhook_endpoints_tenant_name_active
  ON core.webhook_endpoints (tenant_id, lower(name))
  WHERE deleted_at IS NULL;
CREATE INDEX idx_webhook_endpoints_tenant_secret
  ON core.webhook_endpoints (tenant_id, signing_secret_id);
CREATE INDEX idx_webhook_endpoints_tenant_active
  ON core.webhook_endpoints (tenant_id, is_active)
  WHERE deleted_at IS NULL;
CREATE INDEX idx_webhook_endpoints_topics_gin
  ON core.webhook_endpoints USING GIN (event_topics);

CREATE TRIGGER trg_webhook_endpoints_touch
  BEFORE UPDATE ON core.webhook_endpoints
  FOR EACH ROW EXECUTE FUNCTION core.touch_version_and_updated_at();

CREATE TRIGGER audit_core_webhook_endpoints
  AFTER INSERT OR UPDATE OR DELETE ON core.webhook_endpoints
  FOR EACH ROW EXECUTE FUNCTION core.audit_trigger_func();

-- 6. Outbound Webhook Deliveries & DLQ (#14)
CREATE TABLE core.webhook_deliveries (
  id UUID PRIMARY KEY DEFAULT core.uuidv7(),
  tenant_id UUID NOT NULL REFERENCES core.tenants(id) ON DELETE RESTRICT,
  endpoint_id UUID NOT NULL,
  event_topic TEXT NOT NULL,
  idempotency_key TEXT NOT NULL,
  payload_json JSONB NOT NULL DEFAULT '{}'::jsonb,
  status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'delivered', 'retrying', 'dead_letter')),
  attempt_count INT NOT NULL DEFAULT 0 CHECK (attempt_count >= 0),
  last_http_status INT,
  last_error TEXT,
  next_attempt_at TIMESTAMPTZ,
  delivered_at TIMESTAMPTZ,
  trace_id TEXT,
  version BIGINT NOT NULL DEFAULT 1,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  deleted_at TIMESTAMPTZ,
  CONSTRAINT uq_webhook_deliveries_tenant_id UNIQUE (tenant_id, id),
  CONSTRAINT fk_webhook_deliveries_endpoint FOREIGN KEY (tenant_id, endpoint_id)
    REFERENCES core.webhook_endpoints(tenant_id, id) ON DELETE RESTRICT
);

CREATE UNIQUE INDEX uq_webhook_deliveries_tenant_endpoint_idem
  ON core.webhook_deliveries (tenant_id, endpoint_id, idempotency_key);
CREATE INDEX idx_webhook_deliveries_tenant_endpoint
  ON core.webhook_deliveries (tenant_id, endpoint_id);
CREATE INDEX idx_webhook_deliveries_tenant_status_next
  ON core.webhook_deliveries (tenant_id, status, next_attempt_at)
  WHERE deleted_at IS NULL;

CREATE TRIGGER trg_webhook_deliveries_touch
  BEFORE UPDATE ON core.webhook_deliveries
  FOR EACH ROW EXECUTE FUNCTION core.touch_version_and_updated_at();

-- 7. Fail-closed ENABLE + FORCE ROW LEVEL SECURITY
ALTER TABLE core.tenant_quotas ENABLE ROW LEVEL SECURITY;
ALTER TABLE core.tenant_quotas FORCE ROW LEVEL SECURITY;

ALTER TABLE core.tenant_usage_metrics ENABLE ROW LEVEL SECURITY;
ALTER TABLE core.tenant_usage_metrics FORCE ROW LEVEL SECURITY;

ALTER TABLE core.webhook_endpoints ENABLE ROW LEVEL SECURITY;
ALTER TABLE core.webhook_endpoints FORCE ROW LEVEL SECURITY;

ALTER TABLE core.webhook_deliveries ENABLE ROW LEVEL SECURITY;
ALTER TABLE core.webhook_deliveries FORCE ROW LEVEL SECURITY;

CREATE POLICY tenant_isolation ON core.tenant_quotas
  FOR ALL
  USING (tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid)
  WITH CHECK (tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid);

CREATE POLICY tenant_isolation ON core.tenant_usage_metrics
  FOR ALL
  USING (tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid)
  WITH CHECK (tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid);

CREATE POLICY tenant_isolation ON core.webhook_endpoints
  FOR ALL
  USING (tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid)
  WITH CHECK (tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid);

CREATE POLICY tenant_isolation ON core.webhook_deliveries
  FOR ALL
  USING (tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid)
  WITH CHECK (tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid);

-- 8. Seed v0.3 permission catalog codes
INSERT INTO core.permissions (code, module, resource, action, description)
VALUES
  ('core.tenant.provision', 'tenant', 'lifecycle', 'provision', 'Provision new tenants with atomic org unit, seeders, and quotas'),
  ('core.tenant.manage', 'tenant', 'lifecycle', 'manage', 'Suspend, resume, export archive, and purge tenants'),
  ('core.tenant.quota.read', 'tenant', 'quota', 'read', 'Inspect tenant usage summaries and configured quota limits'),
  ('core.tenant.quota.manage', 'tenant', 'quota', 'manage', 'Configure tenant soft and hard quota limits'),
  ('core.iam.api_keys.read', 'iam', 'api_key', 'read', 'List tenant service accounts and API key metadata'),
  ('core.iam.api_keys.manage', 'iam', 'api_key', 'manage', 'Create and revoke service accounts and API keys'),
  ('core.webhook.read', 'webhook', 'endpoint', 'read', 'List outbound webhook endpoints and delivery logs'),
  ('core.webhook.manage', 'webhook', 'endpoint', 'manage', 'Create, update, rotate secret, delete, and replay outbound webhooks')
ON CONFLICT (code) DO NOTHING;

-- 9. Runtime grants for ygg_app
GRANT SELECT, INSERT, UPDATE, DELETE ON
  core.tenant_quotas,
  core.tenant_usage_metrics,
  core.webhook_endpoints,
  core.webhook_deliveries
TO ygg_app;
