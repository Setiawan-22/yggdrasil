ALTER TABLE core.tenant_memberships ENABLE ROW LEVEL SECURITY;
ALTER TABLE core.tenant_memberships FORCE ROW LEVEL SECURITY;

ALTER TABLE app_demo.tickets ENABLE ROW LEVEL SECURITY;
ALTER TABLE app_demo.tickets FORCE ROW LEVEL SECURITY;

ALTER TABLE core.audit_logs ENABLE ROW LEVEL SECURITY;
ALTER TABLE core.audit_logs FORCE ROW LEVEL SECURITY;

-- Fail-closed tenant isolation: NULLIF handles empty '' from System transactions without 22P02 UUID parse errors.
-- Soft-delete filtering (deleted_at IS NULL) stays in queries so soft-delete UPDATEs pass WITH CHECK.
CREATE POLICY tenant_isolation ON core.tenant_memberships
  FOR ALL
  USING (tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid)
  WITH CHECK (tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid);

CREATE POLICY tenant_isolation ON app_demo.tickets
  FOR ALL
  USING (tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid)
  WITH CHECK (tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid);

-- Audit logs are tenant-isolated for ygg_app reads; System transactions (empty app.tenant_id) can read across tenants.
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
  TO ygg_owner
  WITH CHECK (true);

-- SECURITY DEFINER lets the trigger insert into core.audit_logs while ygg_app has SELECT-only access.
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
BEGIN
  IF TG_OP IN ('UPDATE', 'DELETE') THEN
    v_old := to_jsonb(OLD);
  END IF;
  IF TG_OP IN ('INSERT', 'UPDATE') THEN
    v_new := to_jsonb(NEW);
  END IF;

  -- Prefer the mutated row's tenant_id so admin/migration DML records true row ownership.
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
  v_principal_type := NULLIF(pg_catalog.current_setting('app.principal_type', true), '');
  v_trace_id := NULLIF(pg_catalog.current_setting('app.trace_id', true), '');
  v_record_id := COALESCE((v_new->>'id')::uuid, (v_old->>'id')::uuid);

  INSERT INTO core.audit_logs (
    tenant_id,
    user_id,
    principal_type,
    trace_id,
    table_name,
    record_id,
    operation,
    old_data,
    new_data
  ) VALUES (
    v_tenant_id,
    v_user_id,
    v_principal_type,
    v_trace_id,
    TG_TABLE_SCHEMA || '.' || TG_TABLE_NAME,
    v_record_id,
    TG_OP,
    v_old,
    v_new
  );

  RETURN COALESCE(NEW, OLD);
END;
$$;

CREATE TRIGGER audit_core_tenant_memberships
  AFTER INSERT OR UPDATE OR DELETE ON core.tenant_memberships
  FOR EACH ROW EXECUTE FUNCTION core.audit_trigger_func();

CREATE TRIGGER audit_app_demo_tickets
  AFTER INSERT OR UPDATE OR DELETE ON app_demo.tickets
  FOR EACH ROW EXECUTE FUNCTION core.audit_trigger_func();

GRANT USAGE ON SCHEMA core, app_demo TO ygg_app;
GRANT EXECUTE ON FUNCTION core.uuidv7() TO ygg_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON core.users, core.tenant_memberships, app_demo.tickets TO ygg_app;

REVOKE ALL ON core.audit_logs FROM PUBLIC, ygg_app;
GRANT SELECT ON core.audit_logs TO ygg_app;
