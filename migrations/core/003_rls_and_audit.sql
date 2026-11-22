-- 003_rls_and_audit.sql
-- Row-Level Security policies (fail-closed NULLIF), non-recursive membership helpers,
-- audit trigger owned by ygg_audit_writer with sensitive column redaction, and ygg_app grants.

-- Helper function to check tenant membership without triggering RLS recursion on core.tenants.
CREATE OR REPLACE FUNCTION core.is_tenant_member(p_tenant_id UUID)
RETURNS BOOLEAN
LANGUAGE sql
STABLE
SECURITY DEFINER
SET search_path = core, pg_catalog
AS $$
  SELECT EXISTS (
    SELECT 1
    FROM core.tenant_memberships tm
    WHERE tm.tenant_id = p_tenant_id
      AND tm.user_id = NULLIF(pg_catalog.current_setting('app.user_id', true), '')::uuid
      AND tm.status = 'active'
      AND tm.deleted_at IS NULL
  );
$$;

REVOKE ALL ON FUNCTION core.is_tenant_member(UUID) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION core.is_tenant_member(UUID) TO ygg_app;

-- Controlled Authn helper: reads a user's active memberships across tenants during Login / Me / SwitchTenantBranch.
-- Requires either matching app.user_id OR System context, keeping core.tenant_memberships RLS strict for normal queries.
CREATE OR REPLACE FUNCTION core.get_user_memberships(p_user_id UUID)
RETURNS TABLE (
  membership_id UUID,
  tenant_id UUID,
  tenant_slug TEXT,
  tenant_name TEXT,
  tenant_status TEXT,
  theme_tokens JSONB,
  default_org_unit_id UUID,
  roles TEXT[],
  status TEXT
)
LANGUAGE sql
STABLE
SECURITY DEFINER
SET search_path = core, pg_catalog
AS $$
  SELECT
    tm.id AS membership_id,
    t.id AS tenant_id,
    t.slug AS tenant_slug,
    t.name AS tenant_name,
    t.status AS tenant_status,
    t.theme_tokens,
    tm.default_org_unit_id,
    tm.roles,
    tm.status
  FROM core.tenant_memberships tm
  JOIN core.tenants t ON t.id = tm.tenant_id
  WHERE tm.user_id = p_user_id
    AND tm.deleted_at IS NULL
    AND t.deleted_at IS NULL
    AND (
      tm.user_id = NULLIF(pg_catalog.current_setting('app.user_id', true), '')::uuid
      OR pg_catalog.current_setting('app.principal_type', true) = 'System'
    )
  ORDER BY t.created_at ASC;
$$;

REVOKE ALL ON FUNCTION core.get_user_memberships(UUID) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION core.get_user_memberships(UUID) TO ygg_app;

-- Controlled Authn helper: looks up an API key by SHA-256 hash during system authentication before tenant_id is known.
CREATE OR REPLACE FUNCTION core.lookup_api_key_by_hash(p_key_hash TEXT)
RETURNS TABLE (
  api_key_id UUID,
  tenant_id UUID,
  service_account_id UUID,
  service_account_active BOOLEAN,
  roles TEXT[],
  scopes TEXT[],
  expires_at TIMESTAMPTZ,
  revoked_at TIMESTAMPTZ
)
LANGUAGE sql
STABLE
SECURITY DEFINER
SET search_path = core, pg_catalog
AS $$
  SELECT
    ak.id AS api_key_id,
    ak.tenant_id,
    ak.service_account_id,
    sa.is_active AS service_account_active,
    sa.roles,
    ak.scopes,
    ak.expires_at,
    ak.revoked_at
  FROM core.api_keys ak
  JOIN core.service_accounts sa
    ON sa.tenant_id = ak.tenant_id
   AND sa.id = ak.service_account_id
  WHERE ak.key_hash = p_key_hash
    AND sa.deleted_at IS NULL
    AND pg_catalog.current_setting('app.principal_type', true) = 'System'
    AND NULLIF(pg_catalog.current_setting('app.tenant_id', true), '') IS NULL;
$$;

REVOKE ALL ON FUNCTION core.lookup_api_key_by_hash(TEXT) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION core.lookup_api_key_by_hash(TEXT) TO ygg_app;

-- Enable + Force RLS on all tenant-scoped core tables.
ALTER TABLE core.tenants ENABLE ROW LEVEL SECURITY;
ALTER TABLE core.tenants FORCE ROW LEVEL SECURITY;

ALTER TABLE core.org_units ENABLE ROW LEVEL SECURITY;
ALTER TABLE core.org_units FORCE ROW LEVEL SECURITY;

ALTER TABLE core.tenant_memberships ENABLE ROW LEVEL SECURITY;
ALTER TABLE core.tenant_memberships FORCE ROW LEVEL SECURITY;

ALTER TABLE core.groups ENABLE ROW LEVEL SECURITY;
ALTER TABLE core.groups FORCE ROW LEVEL SECURITY;

ALTER TABLE core.group_members ENABLE ROW LEVEL SECURITY;
ALTER TABLE core.group_members FORCE ROW LEVEL SECURITY;

ALTER TABLE core.roles ENABLE ROW LEVEL SECURITY;
ALTER TABLE core.roles FORCE ROW LEVEL SECURITY;

ALTER TABLE core.service_accounts ENABLE ROW LEVEL SECURITY;
ALTER TABLE core.service_accounts FORCE ROW LEVEL SECURITY;

ALTER TABLE core.api_keys ENABLE ROW LEVEL SECURITY;
ALTER TABLE core.api_keys FORCE ROW LEVEL SECURITY;

ALTER TABLE core.cedar_policies ENABLE ROW LEVEL SECURITY;
ALTER TABLE core.cedar_policies FORCE ROW LEVEL SECURITY;

ALTER TABLE core.outbox_events ENABLE ROW LEVEL SECURITY;
ALTER TABLE core.outbox_events FORCE ROW LEVEL SECURITY;

ALTER TABLE core.sequences ENABLE ROW LEVEL SECURITY;
ALTER TABLE core.sequences FORCE ROW LEVEL SECURITY;

ALTER TABLE core.reference_registry ENABLE ROW LEVEL SECURITY;
ALTER TABLE core.reference_registry FORCE ROW LEVEL SECURITY;

ALTER TABLE core.files ENABLE ROW LEVEL SECURITY;
ALTER TABLE core.files FORCE ROW LEVEL SECURITY;

ALTER TABLE core.audit_logs ENABLE ROW LEVEL SECURITY;
ALTER TABLE core.audit_logs FORCE ROW LEVEL SECURITY;

-- core.tenants policies: members can read their tenants; mutations require matching app.tenant_id.
CREATE POLICY tenants_member_select ON core.tenants
  FOR SELECT
  USING (
    id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid
    OR core.is_tenant_member(id)
  );

CREATE POLICY tenants_tenant_write ON core.tenants
  FOR ALL
  USING (id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid)
  WITH CHECK (id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid);

-- Strictly tenant-isolated tables.
CREATE POLICY tenant_isolation ON core.org_units
  FOR ALL
  USING (tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid)
  WITH CHECK (tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid);

CREATE POLICY tenant_isolation ON core.tenant_memberships
  FOR ALL
  USING (tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid)
  WITH CHECK (tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid);

CREATE POLICY tenant_isolation ON core.groups
  FOR ALL
  USING (tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid)
  WITH CHECK (tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid);

CREATE POLICY tenant_isolation ON core.group_members
  FOR ALL
  USING (tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid)
  WITH CHECK (tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid);

CREATE POLICY tenant_isolation ON core.service_accounts
  FOR ALL
  USING (tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid)
  WITH CHECK (tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid);

CREATE POLICY tenant_isolation ON core.api_keys
  FOR ALL
  USING (tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid)
  WITH CHECK (tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid);

CREATE POLICY tenant_isolation ON core.outbox_events
  FOR ALL
  USING (tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid)
  WITH CHECK (tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid);

CREATE POLICY tenant_isolation ON core.sequences
  FOR ALL
  USING (tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid)
  WITH CHECK (tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid);

CREATE POLICY tenant_isolation ON core.reference_registry
  FOR ALL
  USING (tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid)
  WITH CHECK (tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid);

CREATE POLICY tenant_isolation ON core.files
  FOR ALL
  USING (tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid)
  WITH CHECK (tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid);

-- core.roles & core.cedar_policies: global rows (tenant_id IS NULL) are read-only to tenants;
-- System context (empty app.tenant_id) can manage global rows; tenants can manage only their own rows.
CREATE POLICY roles_read ON core.roles
  FOR SELECT
  USING (
    tenant_id IS NULL
    OR tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid
  );

CREATE POLICY roles_write ON core.roles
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

CREATE POLICY cedar_policies_read ON core.cedar_policies
  FOR SELECT
  USING (
    tenant_id IS NULL
    OR tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid
  );

CREATE POLICY cedar_policies_write ON core.cedar_policies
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

-- core.audit_logs policies: ygg_app has SELECT-only; ygg_audit_writer inserts via trigger.
CREATE POLICY audit_logs_read_isolation ON core.audit_logs
  FOR SELECT
  TO ygg_app
  USING (
    tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid
    OR (
      pg_catalog.current_setting('app.principal_type', true) = 'System'
      AND NULLIF(pg_catalog.current_setting('app.tenant_id', true), '') IS NULL
    )
  );

CREATE POLICY audit_logs_trigger_insert ON core.audit_logs
  FOR INSERT
  TO ygg_audit_writer
  WITH CHECK (true);

-- Audit trigger function owned by ygg_audit_writer (BYPASSRLS + SECURITY DEFINER).
-- Redacts sensitive credential columns before persisting old_data/new_data JSONB (NBH-08).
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
  v_principal_type TEXT;
  v_trace_id TEXT;
  v_record_id UUID;
  c_redacted_keys CONSTANT TEXT[] := ARRAY[
    'password_hash',
    'token_hash',
    'refresh_token_hash',
    'csrf_token_hash',
    'key_hash'
  ];
BEGIN
  IF TG_OP IN ('UPDATE', 'DELETE') THEN
    v_old := to_jsonb(OLD) - c_redacted_keys;
  END IF;
  IF TG_OP IN ('INSERT', 'UPDATE') THEN
    v_new := to_jsonb(NEW) - c_redacted_keys;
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
  v_principal_type := COALESCE(
    NULLIF(pg_catalog.current_setting('app.principal_type', true), ''),
    'System'
  );
  v_trace_id := NULLIF(pg_catalog.current_setting('app.trace_id', true), '');
  v_record_id := COALESCE((v_new->>'id')::uuid, (v_old->>'id')::uuid);

  INSERT INTO core.audit_logs (
    tenant_id,
    user_id,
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

-- Attach audit trigger to core operational & identity tables.
CREATE TRIGGER audit_core_users
  AFTER INSERT OR UPDATE OR DELETE ON core.users
  FOR EACH ROW EXECUTE FUNCTION core.audit_trigger_func();

CREATE TRIGGER audit_core_tenants
  AFTER INSERT OR UPDATE OR DELETE ON core.tenants
  FOR EACH ROW EXECUTE FUNCTION core.audit_trigger_func();

CREATE TRIGGER audit_core_org_units
  AFTER INSERT OR UPDATE OR DELETE ON core.org_units
  FOR EACH ROW EXECUTE FUNCTION core.audit_trigger_func();

CREATE TRIGGER audit_core_tenant_memberships
  AFTER INSERT OR UPDATE OR DELETE ON core.tenant_memberships
  FOR EACH ROW EXECUTE FUNCTION core.audit_trigger_func();

CREATE TRIGGER audit_core_groups
  AFTER INSERT OR UPDATE OR DELETE ON core.groups
  FOR EACH ROW EXECUTE FUNCTION core.audit_trigger_func();

CREATE TRIGGER audit_core_group_members
  AFTER INSERT OR UPDATE OR DELETE ON core.group_members
  FOR EACH ROW EXECUTE FUNCTION core.audit_trigger_func();

CREATE TRIGGER audit_core_roles
  AFTER INSERT OR UPDATE OR DELETE ON core.roles
  FOR EACH ROW EXECUTE FUNCTION core.audit_trigger_func();

CREATE TRIGGER audit_core_service_accounts
  AFTER INSERT OR UPDATE OR DELETE ON core.service_accounts
  FOR EACH ROW EXECUTE FUNCTION core.audit_trigger_func();

CREATE TRIGGER audit_core_api_keys
  AFTER INSERT OR UPDATE OR DELETE ON core.api_keys
  FOR EACH ROW EXECUTE FUNCTION core.audit_trigger_func();

CREATE TRIGGER audit_core_cedar_policies
  AFTER INSERT OR UPDATE OR DELETE ON core.cedar_policies
  FOR EACH ROW EXECUTE FUNCTION core.audit_trigger_func();

CREATE TRIGGER audit_core_files
  AFTER INSERT OR UPDATE OR DELETE ON core.files
  FOR EACH ROW EXECUTE FUNCTION core.audit_trigger_func();

-- Grants for ygg_audit_writer (only schema usage + INSERT on core.audit_logs)
GRANT USAGE ON SCHEMA core TO ygg_audit_writer;
GRANT INSERT ON core.audit_logs TO ygg_audit_writer;

-- Least-privilege runtime grants for ygg_app
GRANT USAGE ON SCHEMA core TO ygg_app;
GRANT EXECUTE ON FUNCTION core.uuidv7() TO ygg_app;
GRANT EXECUTE ON FUNCTION core.org_unit_kind_rank(TEXT) TO ygg_app;

GRANT SELECT, INSERT, UPDATE, DELETE ON
  core.users,
  core.tenants,
  core.org_units,
  core.tenant_memberships,
  core.groups,
  core.group_members,
  core.permissions,
  core.roles,
  core.service_accounts,
  core.api_keys,
  core.sessions,
  core.auth_tokens,
  core.cedar_policies,
  core.outbox_events,
  core.sequences,
  core.reference_registry,
  core.files,
  core.seeder_history
TO ygg_app;

REVOKE ALL ON core.audit_logs FROM PUBLIC, ygg_app;
GRANT SELECT ON core.audit_logs TO ygg_app;
