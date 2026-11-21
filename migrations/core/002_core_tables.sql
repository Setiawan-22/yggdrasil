-- 002_core_tables.sql
-- Core schema tables (ERD_V0_1.md Revisi 3): global identity, tenant/org hierarchy,
-- IAM/Cedar, outbox, sequences, reference registry, files, seeder history, and partitioned audit logs.

-- 1. Global identity (outside RLS)
CREATE TABLE core.users (
  id UUID PRIMARY KEY DEFAULT core.uuidv7(),
  email TEXT NOT NULL,
  password_hash TEXT NOT NULL,
  display_name TEXT NOT NULL,
  phone TEXT,
  description TEXT,
  avatar_url TEXT,
  locale TEXT NOT NULL DEFAULT 'id-ID',
  timezone TEXT NOT NULL DEFAULT 'Asia/Jakarta',
  is_active BOOLEAN NOT NULL DEFAULT true,
  email_verified_at TIMESTAMPTZ,
  last_login_at TIMESTAMPTZ,
  version BIGINT NOT NULL DEFAULT 1,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  deleted_at TIMESTAMPTZ
);

CREATE UNIQUE INDEX uq_users_email_active
  ON core.users (lower(email))
  WHERE deleted_at IS NULL;

CREATE TRIGGER trg_users_touch
  BEFORE UPDATE ON core.users
  FOR EACH ROW EXECUTE FUNCTION core.touch_version_and_updated_at();

-- 2. Tenants
CREATE TABLE core.tenants (
  id UUID PRIMARY KEY DEFAULT core.uuidv7(),
  slug TEXT NOT NULL CHECK (slug ~ '^[a-z0-9][a-z0-9-]{1,62}$'),
  name TEXT NOT NULL,
  status TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'suspended')),
  theme_tokens JSONB NOT NULL DEFAULT '{}'::jsonb,
  version BIGINT NOT NULL DEFAULT 1,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  created_by UUID,
  updated_by UUID,
  deleted_at TIMESTAMPTZ
);

CREATE UNIQUE INDEX uq_tenants_slug_active
  ON core.tenants (lower(slug))
  WHERE deleted_at IS NULL;

CREATE TRIGGER trg_tenants_touch
  BEFORE UPDATE ON core.tenants
  FOR EACH ROW EXECUTE FUNCTION core.touch_version_and_updated_at();

-- 3. Organizational Units (ltree hierarchy maintained by trigger)
CREATE TABLE core.org_units (
  id UUID PRIMARY KEY DEFAULT core.uuidv7(),
  tenant_id UUID NOT NULL REFERENCES core.tenants(id) ON DELETE RESTRICT,
  parent_id UUID,
  kind TEXT NOT NULL CHECK (kind IN ('company', 'branch', 'division', 'department')),
  code TEXT NOT NULL CHECK (code ~ '^[A-Za-z0-9_]+$'),
  name TEXT NOT NULL,
  description TEXT,
  path ltree NOT NULL,
  version BIGINT NOT NULL DEFAULT 1,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  created_by UUID,
  updated_by UUID,
  deleted_at TIMESTAMPTZ,
  CONSTRAINT uq_org_units_tenant_id UNIQUE (tenant_id, id),
  CONSTRAINT fk_org_units_parent FOREIGN KEY (tenant_id, parent_id)
    REFERENCES core.org_units(tenant_id, id) ON DELETE RESTRICT
);

CREATE UNIQUE INDEX uq_org_units_tenant_code_active
  ON core.org_units (tenant_id, lower(code))
  WHERE deleted_at IS NULL;
CREATE INDEX idx_org_units_tenant_parent
  ON core.org_units (tenant_id, parent_id);
CREATE INDEX idx_org_units_path_gist
  ON core.org_units USING GIST (path);

CREATE OR REPLACE FUNCTION core.org_unit_kind_rank(p_kind TEXT)
RETURNS INT
LANGUAGE sql
IMMUTABLE
SET search_path = pg_catalog
AS $$
  SELECT CASE p_kind
    WHEN 'company' THEN 1
    WHEN 'branch' THEN 2
    WHEN 'division' THEN 3
    WHEN 'department' THEN 4
    ELSE 0
  END;
$$;

CREATE OR REPLACE FUNCTION core.org_units_maintain_path()
RETURNS TRIGGER
LANGUAGE plpgsql
SET search_path = core, public, pg_catalog
AS $$
DECLARE
  v_parent_path ltree;
  v_parent_kind TEXT;
BEGIN
  IF NEW.parent_id IS NULL THEN
    NEW.path := text2ltree(lower(NEW.code));
    RETURN NEW;
  END IF;

  IF NEW.parent_id = NEW.id THEN
    RAISE EXCEPTION 'org_unit cannot be its own parent (id=%)', NEW.id
      USING ERRCODE = 'check_violation';
  END IF;

  SELECT path, kind
  INTO v_parent_path, v_parent_kind
  FROM core.org_units
  WHERE tenant_id = NEW.tenant_id
    AND id = NEW.parent_id
    AND deleted_at IS NULL;

  IF NOT FOUND THEN
    RAISE EXCEPTION 'parent org_unit % not found in tenant %', NEW.parent_id, NEW.tenant_id
      USING ERRCODE = 'foreign_key_violation';
  END IF;

  IF core.org_unit_kind_rank(NEW.kind) <= core.org_unit_kind_rank(v_parent_kind) THEN
    RAISE EXCEPTION 'invalid org_unit hierarchy: % cannot sit under %', NEW.kind, v_parent_kind
      USING ERRCODE = 'check_violation';
  END IF;

  IF TG_OP = 'UPDATE' AND OLD.path IS NOT NULL AND v_parent_path <@ OLD.path THEN
    RAISE EXCEPTION 'cycle detected in org_units hierarchy for id %', NEW.id
      USING ERRCODE = 'check_violation';
  END IF;

  NEW.path := v_parent_path || text2ltree(lower(NEW.code));
  RETURN NEW;
END;
$$;

CREATE OR REPLACE FUNCTION core.org_units_propagate_subtree()
RETURNS TRIGGER
LANGUAGE plpgsql
SET search_path = core, public, pg_catalog
AS $$
BEGIN
  UPDATE core.org_units
  SET path = NEW.path || subpath(path, nlevel(OLD.path))
  WHERE tenant_id = NEW.tenant_id
    AND path <@ OLD.path
    AND id <> NEW.id;
  RETURN NULL;
END;
$$;

CREATE TRIGGER trg_org_units_maintain_path
  BEFORE INSERT OR UPDATE OF parent_id, code, kind ON core.org_units
  FOR EACH ROW EXECUTE FUNCTION core.org_units_maintain_path();

CREATE TRIGGER trg_org_units_propagate_subtree
  AFTER UPDATE OF parent_id, code, path ON core.org_units
  FOR EACH ROW
  WHEN (pg_trigger_depth() = 0 AND OLD.path IS DISTINCT FROM NEW.path)
  EXECUTE FUNCTION core.org_units_propagate_subtree();

CREATE TRIGGER trg_org_units_touch
  BEFORE UPDATE ON core.org_units
  FOR EACH ROW EXECUTE FUNCTION core.touch_version_and_updated_at();

-- 4. Tenant memberships (business actor identity per tenant)
CREATE TABLE core.tenant_memberships (
  id UUID PRIMARY KEY DEFAULT core.uuidv7(),
  tenant_id UUID NOT NULL REFERENCES core.tenants(id) ON DELETE RESTRICT,
  user_id UUID NOT NULL REFERENCES core.users(id) ON DELETE RESTRICT,
  default_org_unit_id UUID,
  job_title TEXT,
  description TEXT,
  roles TEXT[] NOT NULL DEFAULT '{}',
  status TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'invited', 'disabled')),
  version BIGINT NOT NULL DEFAULT 1,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  created_by UUID,
  updated_by UUID,
  deleted_at TIMESTAMPTZ,
  CONSTRAINT uq_tenant_memberships_tenant_id UNIQUE (tenant_id, id),
  CONSTRAINT fk_tenant_memberships_org_unit FOREIGN KEY (tenant_id, default_org_unit_id)
    REFERENCES core.org_units(tenant_id, id) ON DELETE RESTRICT
);

CREATE UNIQUE INDEX uq_tenant_memberships_active
  ON core.tenant_memberships (tenant_id, user_id)
  WHERE deleted_at IS NULL;
CREATE INDEX idx_tenant_memberships_user_id
  ON core.tenant_memberships (user_id);
CREATE INDEX idx_tenant_memberships_tenant_org_unit
  ON core.tenant_memberships (tenant_id, default_org_unit_id);
CREATE INDEX idx_tenant_memberships_roles_gin
  ON core.tenant_memberships USING GIN (roles);

CREATE TRIGGER trg_tenant_memberships_touch
  BEFORE UPDATE ON core.tenant_memberships
  FOR EACH ROW EXECUTE FUNCTION core.touch_version_and_updated_at();

-- 5. Groups & Group Members
CREATE TABLE core.groups (
  id UUID PRIMARY KEY DEFAULT core.uuidv7(),
  tenant_id UUID NOT NULL REFERENCES core.tenants(id) ON DELETE RESTRICT,
  org_unit_id UUID,
  code TEXT NOT NULL,
  name TEXT NOT NULL,
  description TEXT,
  roles TEXT[] NOT NULL DEFAULT '{}',
  version BIGINT NOT NULL DEFAULT 1,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  created_by UUID,
  updated_by UUID,
  deleted_at TIMESTAMPTZ,
  CONSTRAINT uq_groups_tenant_id UNIQUE (tenant_id, id),
  CONSTRAINT fk_groups_org_unit FOREIGN KEY (tenant_id, org_unit_id)
    REFERENCES core.org_units(tenant_id, id) ON DELETE RESTRICT
);

CREATE UNIQUE INDEX uq_groups_tenant_code_active
  ON core.groups (tenant_id, lower(code))
  WHERE deleted_at IS NULL;
CREATE INDEX idx_groups_tenant_org_unit
  ON core.groups (tenant_id, org_unit_id);
CREATE INDEX idx_groups_roles_gin
  ON core.groups USING GIN (roles);

CREATE TRIGGER trg_groups_touch
  BEFORE UPDATE ON core.groups
  FOR EACH ROW EXECUTE FUNCTION core.touch_version_and_updated_at();

CREATE TABLE core.group_members (
  id UUID PRIMARY KEY DEFAULT core.uuidv7(),
  tenant_id UUID NOT NULL,
  group_id UUID NOT NULL,
  membership_id UUID NOT NULL,
  role_in_group TEXT NOT NULL DEFAULT 'member' CHECK (role_in_group IN ('lead', 'member')),
  version BIGINT NOT NULL DEFAULT 1,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  created_by UUID,
  updated_by UUID,
  deleted_at TIMESTAMPTZ,
  CONSTRAINT fk_group_members_group FOREIGN KEY (tenant_id, group_id)
    REFERENCES core.groups(tenant_id, id) ON DELETE RESTRICT,
  CONSTRAINT fk_group_members_membership FOREIGN KEY (tenant_id, membership_id)
    REFERENCES core.tenant_memberships(tenant_id, id) ON DELETE RESTRICT
);

CREATE UNIQUE INDEX uq_group_members_active
  ON core.group_members (tenant_id, group_id, membership_id)
  WHERE deleted_at IS NULL;
CREATE INDEX idx_group_members_tenant_membership
  ON core.group_members (tenant_id, membership_id);

CREATE TRIGGER trg_group_members_touch
  BEFORE UPDATE ON core.group_members
  FOR EACH ROW EXECUTE FUNCTION core.touch_version_and_updated_at();

-- 6. Permissions & Roles catalog
CREATE TABLE core.permissions (
  code TEXT PRIMARY KEY,
  module TEXT NOT NULL,
  resource TEXT NOT NULL,
  action TEXT NOT NULL,
  description TEXT NOT NULL,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX idx_permissions_module_resource
  ON core.permissions (module, resource);

CREATE TABLE core.roles (
  id UUID PRIMARY KEY DEFAULT core.uuidv7(),
  tenant_id UUID REFERENCES core.tenants(id) ON DELETE RESTRICT,
  code TEXT NOT NULL,
  name TEXT NOT NULL,
  description TEXT,
  is_system BOOLEAN NOT NULL DEFAULT false,
  permission_codes TEXT[] NOT NULL DEFAULT '{}',
  version BIGINT NOT NULL DEFAULT 1,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  created_by UUID,
  updated_by UUID,
  deleted_at TIMESTAMPTZ
);

CREATE UNIQUE INDEX uq_roles_tenant_code_active
  ON core.roles (tenant_id, code) NULLS NOT DISTINCT
  WHERE deleted_at IS NULL;
CREATE INDEX idx_roles_permission_codes_gin
  ON core.roles USING GIN (permission_codes);

CREATE TRIGGER trg_roles_touch
  BEFORE UPDATE ON core.roles
  FOR EACH ROW EXECUTE FUNCTION core.touch_version_and_updated_at();

-- 7. Service Accounts & API Keys
CREATE TABLE core.service_accounts (
  id UUID PRIMARY KEY DEFAULT core.uuidv7(),
  tenant_id UUID NOT NULL REFERENCES core.tenants(id) ON DELETE RESTRICT,
  name TEXT NOT NULL,
  description TEXT,
  roles TEXT[] NOT NULL DEFAULT '{}',
  is_active BOOLEAN NOT NULL DEFAULT true,
  version BIGINT NOT NULL DEFAULT 1,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  created_by UUID,
  updated_by UUID,
  deleted_at TIMESTAMPTZ,
  CONSTRAINT uq_service_accounts_tenant_id UNIQUE (tenant_id, id)
);

CREATE UNIQUE INDEX uq_service_accounts_tenant_name_active
  ON core.service_accounts (tenant_id, lower(name))
  WHERE deleted_at IS NULL;
CREATE INDEX idx_service_accounts_roles_gin
  ON core.service_accounts USING GIN (roles);

CREATE TRIGGER trg_service_accounts_touch
  BEFORE UPDATE ON core.service_accounts
  FOR EACH ROW EXECUTE FUNCTION core.touch_version_and_updated_at();

CREATE TABLE core.api_keys (
  id UUID PRIMARY KEY DEFAULT core.uuidv7(),
  tenant_id UUID NOT NULL,
  service_account_id UUID NOT NULL,
  name TEXT NOT NULL,
  key_prefix TEXT NOT NULL,
  key_hash TEXT NOT NULL UNIQUE,
  scopes TEXT[] NOT NULL DEFAULT '{}',
  expires_at TIMESTAMPTZ,
  last_used_at TIMESTAMPTZ,
  revoked_at TIMESTAMPTZ,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  created_by UUID,
  CONSTRAINT fk_api_keys_service_account FOREIGN KEY (tenant_id, service_account_id)
    REFERENCES core.service_accounts(tenant_id, id) ON DELETE RESTRICT
);

CREATE INDEX idx_api_keys_tenant_service_account
  ON core.api_keys (tenant_id, service_account_id);
CREATE INDEX idx_api_keys_scopes_gin
  ON core.api_keys USING GIN (scopes);

-- 8. Sessions & Auth Tokens (outside RLS; managed by Kernel Authn in system context)
CREATE TABLE core.sessions (
  id UUID PRIMARY KEY DEFAULT core.uuidv7(),
  user_id UUID NOT NULL REFERENCES core.users(id) ON DELETE RESTRICT,
  active_tenant_id UUID REFERENCES core.tenants(id) ON DELETE RESTRICT,
  active_org_unit_id UUID,
  token_hash TEXT NOT NULL UNIQUE,
  refresh_token_hash TEXT UNIQUE,
  csrf_token_hash TEXT,
  user_agent TEXT,
  ip_address INET,
  last_seen_at TIMESTAMPTZ,
  expires_at TIMESTAMPTZ NOT NULL,
  revoked_at TIMESTAMPTZ,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX idx_sessions_user_id
  ON core.sessions (user_id);
CREATE INDEX idx_sessions_active_tenant_id
  ON core.sessions (active_tenant_id);

CREATE TABLE core.auth_tokens (
  id UUID PRIMARY KEY DEFAULT core.uuidv7(),
  user_id UUID NOT NULL REFERENCES core.users(id) ON DELETE RESTRICT,
  tenant_id UUID REFERENCES core.tenants(id) ON DELETE RESTRICT,
  purpose TEXT NOT NULL CHECK (purpose IN ('email_verify', 'password_reset', 'invite')),
  token_hash TEXT NOT NULL UNIQUE,
  expires_at TIMESTAMPTZ NOT NULL,
  consumed_at TIMESTAMPTZ,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  created_by UUID
);

CREATE INDEX idx_auth_tokens_user_id
  ON core.auth_tokens (user_id);
CREATE INDEX idx_auth_tokens_expires_unconsumed
  ON core.auth_tokens (expires_at)
  WHERE consumed_at IS NULL;

-- 9. Cedar Policies
CREATE TABLE core.cedar_policies (
  id UUID PRIMARY KEY DEFAULT core.uuidv7(),
  tenant_id UUID REFERENCES core.tenants(id) ON DELETE RESTRICT,
  policy_id TEXT NOT NULL,
  name TEXT NOT NULL,
  description TEXT,
  cedar_text TEXT NOT NULL,
  is_active BOOLEAN NOT NULL DEFAULT true,
  version BIGINT NOT NULL DEFAULT 1,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  created_by UUID,
  updated_by UUID,
  deleted_at TIMESTAMPTZ
);

CREATE UNIQUE INDEX uq_cedar_policies_tenant_policy_active
  ON core.cedar_policies (tenant_id, policy_id) NULLS NOT DISTINCT
  WHERE deleted_at IS NULL;
CREATE INDEX idx_cedar_policies_tenant_active
  ON core.cedar_policies (tenant_id, is_active)
  WHERE deleted_at IS NULL;

CREATE TRIGGER trg_cedar_policies_touch
  BEFORE UPDATE ON core.cedar_policies
  FOR EACH ROW EXECUTE FUNCTION core.touch_version_and_updated_at();

-- 10. Transactional Outbox Events
CREATE TABLE core.outbox_events (
  id UUID PRIMARY KEY DEFAULT core.uuidv7(),
  tenant_id UUID NOT NULL,
  topic TEXT NOT NULL,
  idempotency_key TEXT NOT NULL,
  payload BYTEA NOT NULL,
  trace_id TEXT,
  status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'published', 'dead_letter')),
  attempts INT NOT NULL DEFAULT 0,
  next_attempt_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  last_error TEXT,
  published_at TIMESTAMPTZ,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE UNIQUE INDEX uq_outbox_tenant_idempotency
  ON core.outbox_events (tenant_id, idempotency_key);
CREATE INDEX idx_outbox_pending_dispatch
  ON core.outbox_events (next_attempt_at, created_at)
  WHERE published_at IS NULL AND status = 'pending';

-- 11. Atomic Sequences
CREATE TABLE core.sequences (
  id UUID PRIMARY KEY DEFAULT core.uuidv7(),
  tenant_id UUID NOT NULL,
  org_unit_id UUID,
  scope_key TEXT NOT NULL,
  prefix TEXT NOT NULL,
  current_value BIGINT NOT NULL DEFAULT 0,
  pad_length INT NOT NULL DEFAULT 4,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  CONSTRAINT fk_sequences_org_unit FOREIGN KEY (tenant_id, org_unit_id)
    REFERENCES core.org_units(tenant_id, id) ON DELETE RESTRICT
);

CREATE UNIQUE INDEX uq_sequences_tenant_org_scope
  ON core.sequences (tenant_id, org_unit_id, scope_key) NULLS NOT DISTINCT;
CREATE INDEX idx_sequences_tenant_org_unit
  ON core.sequences (tenant_id, org_unit_id);

-- 12. Cross-Module Reference Registry
CREATE TABLE core.reference_registry (
  id UUID PRIMARY KEY DEFAULT core.uuidv7(),
  tenant_id UUID NOT NULL,
  source_module TEXT NOT NULL,
  source_entity TEXT NOT NULL,
  source_id UUID NOT NULL,
  target_entity TEXT NOT NULL,
  target_id UUID NOT NULL,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE UNIQUE INDEX uq_ref_registry_link
  ON core.reference_registry (tenant_id, source_entity, source_id, target_entity, target_id);
CREATE INDEX idx_ref_registry_target
  ON core.reference_registry (tenant_id, target_entity, target_id);

-- 13. Files metadata
CREATE TABLE core.files (
  id UUID PRIMARY KEY DEFAULT core.uuidv7(),
  tenant_id UUID NOT NULL,
  storage_driver TEXT NOT NULL,
  object_key TEXT NOT NULL,
  filename TEXT NOT NULL,
  mime_type TEXT NOT NULL,
  size_bytes BIGINT NOT NULL CHECK (size_bytes >= 0),
  sha256 TEXT NOT NULL,
  version BIGINT NOT NULL DEFAULT 1,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  created_by UUID,
  updated_by UUID,
  deleted_at TIMESTAMPTZ,
  CONSTRAINT uq_files_tenant_id UNIQUE (tenant_id, id)
);

CREATE UNIQUE INDEX uq_files_tenant_object_key_active
  ON core.files (tenant_id, object_key)
  WHERE deleted_at IS NULL;

CREATE TRIGGER trg_files_touch
  BEFORE UPDATE ON core.files
  FOR EACH ROW EXECUTE FUNCTION core.touch_version_and_updated_at();

-- 14. Idempotent Seeder History (outside RLS)
CREATE TABLE core.seeder_history (
  id UUID PRIMARY KEY DEFAULT core.uuidv7(),
  seeder_key TEXT NOT NULL,
  tenant_id UUID REFERENCES core.tenants(id) ON DELETE RESTRICT,
  checksum TEXT NOT NULL,
  applied_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE UNIQUE INDEX uq_seeder_history_key_tenant
  ON core.seeder_history (seeder_key, tenant_id) NULLS NOT DISTINCT;

-- 15. Partitioned Audit Logs (RANGE partitioned by created_at)
CREATE TABLE core.audit_logs (
  seq BIGINT GENERATED ALWAYS AS IDENTITY NOT NULL,
  id UUID NOT NULL DEFAULT core.uuidv7(),
  tenant_id UUID,
  user_id UUID,
  principal_type TEXT NOT NULL CHECK (principal_type IN ('User', 'ServiceAccount', 'System')),
  trace_id TEXT,
  schema_name TEXT NOT NULL,
  table_name TEXT NOT NULL,
  record_id UUID,
  action TEXT NOT NULL CHECK (action IN ('INSERT', 'UPDATE', 'DELETE')),
  old_data JSONB,
  new_data JSONB,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (seq, created_at)
) PARTITION BY RANGE (created_at);

CREATE TABLE core.audit_logs_2026_11
  PARTITION OF core.audit_logs
  FOR VALUES FROM ('2026-11-01 00:00:00+00') TO ('2026-12-01 00:00:00+00');

CREATE TABLE core.audit_logs_2026_12
  PARTITION OF core.audit_logs
  FOR VALUES FROM ('2026-12-01 00:00:00+00') TO ('2027-01-01 00:00:00+00');

CREATE TABLE core.audit_logs_2027_01
  PARTITION OF core.audit_logs
  FOR VALUES FROM ('2027-01-01 00:00:00+00') TO ('2027-02-01 00:00:00+00');

CREATE TABLE core.audit_logs_default
  PARTITION OF core.audit_logs DEFAULT;

CREATE INDEX idx_audit_logs_tenant_created
  ON core.audit_logs (tenant_id, created_at DESC);
CREATE INDEX idx_audit_logs_trace_id
  ON core.audit_logs (trace_id);
CREATE INDEX idx_audit_logs_record_id
  ON core.audit_logs (record_id);
