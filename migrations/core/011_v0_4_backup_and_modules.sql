-- Yggdrasil Engine v0.4 — Backup & Restore Runner + K10 Out-of-Process gRPC Modules (Expand-only)
-- - Adds core.backup_schedules, core.backup_runs, core.external_modules (system/platform-level)
-- - Seeds core.admin.backup.manage and core.admin.module.manage permissions
-- - Grants runtime access to ygg_app

-- 1. Backup Schedules
CREATE TABLE core.backup_schedules (
  id UUID PRIMARY KEY DEFAULT core.uuidv7(),
  name TEXT NOT NULL,
  cron_expr TEXT NOT NULL,
  retention_count INT NOT NULL DEFAULT 7 CHECK (retention_count >= 1 AND retention_count <= 365),
  storage_prefix TEXT NOT NULL DEFAULT 'backups/postgres',
  include_globals BOOLEAN NOT NULL DEFAULT false,
  is_active BOOLEAN NOT NULL DEFAULT true,
  version BIGINT NOT NULL DEFAULT 1,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  created_by UUID,
  updated_by UUID,
  deleted_at TIMESTAMPTZ
);

CREATE UNIQUE INDEX uq_backup_schedules_name_active
  ON core.backup_schedules (lower(name))
  WHERE deleted_at IS NULL;

CREATE TRIGGER trg_backup_schedules_touch
  BEFORE UPDATE ON core.backup_schedules
  FOR EACH ROW EXECUTE FUNCTION core.touch_version_and_updated_at();

CREATE TRIGGER audit_core_backup_schedules
  AFTER INSERT OR UPDATE OR DELETE ON core.backup_schedules
  FOR EACH ROW EXECUTE FUNCTION core.audit_trigger_func();

-- 2. Backup Runs
CREATE TABLE core.backup_runs (
  id UUID PRIMARY KEY DEFAULT core.uuidv7(),
  schedule_id UUID REFERENCES core.backup_schedules(id) ON DELETE SET NULL,
  trigger_kind TEXT NOT NULL CHECK (trigger_kind IN ('manual', 'scheduled')),
  status TEXT NOT NULL DEFAULT 'queued' CHECK (status IN ('queued', 'running', 'completed', 'failed')),
  object_key TEXT NOT NULL DEFAULT '',
  size_bytes BIGINT NOT NULL DEFAULT 0 CHECK (size_bytes >= 0),
  sha256_checksum TEXT NOT NULL DEFAULT '',
  pg_version TEXT NOT NULL DEFAULT '',
  started_at TIMESTAMPTZ,
  finished_at TIMESTAMPTZ,
  error_message TEXT,
  version BIGINT NOT NULL DEFAULT 1,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  triggered_by UUID
);

CREATE INDEX idx_backup_runs_schedule_id
  ON core.backup_runs (schedule_id);
CREATE INDEX idx_backup_runs_status_created
  ON core.backup_runs (status, created_at DESC);

CREATE TRIGGER trg_backup_runs_touch
  BEFORE UPDATE ON core.backup_runs
  FOR EACH ROW EXECUTE FUNCTION core.touch_version_and_updated_at();

CREATE TRIGGER audit_core_backup_runs
  AFTER INSERT OR UPDATE OR DELETE ON core.backup_runs
  FOR EACH ROW EXECUTE FUNCTION core.audit_trigger_func();

-- 3. K10 Out-of-Process External Modules
CREATE TABLE core.external_modules (
  id UUID PRIMARY KEY DEFAULT core.uuidv7(),
  module_key TEXT NOT NULL,
  display_name TEXT NOT NULL,
  endpoint_url TEXT NOT NULL CHECK (endpoint_url ~ '^https?://'),
  capabilities TEXT[] NOT NULL DEFAULT '{}',
  auth_secret_ciphertext BYTEA,
  status TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'disabled', 'unhealthy')),
  last_health_at TIMESTAMPTZ,
  last_health_error TEXT,
  version BIGINT NOT NULL DEFAULT 1,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  deleted_at TIMESTAMPTZ
);

CREATE UNIQUE INDEX uq_external_modules_key_active
  ON core.external_modules (lower(module_key))
  WHERE deleted_at IS NULL;

CREATE TRIGGER trg_external_modules_touch
  BEFORE UPDATE ON core.external_modules
  FOR EACH ROW EXECUTE FUNCTION core.touch_version_and_updated_at();

CREATE TRIGGER audit_core_external_modules
  AFTER INSERT OR UPDATE OR DELETE ON core.external_modules
  FOR EACH ROW EXECUTE FUNCTION core.audit_trigger_func();

-- 4. Seed v0.4 Backup & External Module Permissions
INSERT INTO core.permissions (code, module, resource, action, description)
VALUES
  ('core.admin.backup.manage', 'admin', 'backup', 'manage', 'Manage database backup schedules, trigger backups, and execute verified restores'),
  ('core.admin.module.manage', 'admin', 'module', 'manage', 'Register, health-check, and toggle out-of-process gRPC modules')
ON CONFLICT (code) DO NOTHING;

-- 5. Runtime grants for ygg_app
GRANT SELECT, INSERT, UPDATE, DELETE ON
  core.backup_schedules,
  core.backup_runs,
  core.external_modules
TO ygg_app;
