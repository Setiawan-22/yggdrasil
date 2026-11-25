-- 006_v0_2_roles_branch_scope.sql
-- Expand-only v0.2 migration: branch_scope on core.roles, audit trigger on core.sessions,
-- and idempotent seeding of core IAM & Admin Console v1 permissions.

ALTER TABLE core.roles
  ADD COLUMN IF NOT EXISTS branch_scope TEXT NOT NULL DEFAULT 'own_branch'
  CHECK (branch_scope IN ('own_branch', 'all_branches'));

DROP TRIGGER IF EXISTS audit_core_sessions ON core.sessions;
CREATE TRIGGER audit_core_sessions
  AFTER INSERT OR UPDATE OR DELETE ON core.sessions
  FOR EACH ROW EXECUTE FUNCTION core.audit_trigger_func();

INSERT INTO core.permissions (code, module, resource, action, description)
VALUES
  ('shell.manifest.read', 'shell', 'manifest', 'read', 'Read workspace shell manifest and navigation'),
  ('shell.nav.view', 'shell', 'navigation', 'view', 'View application navigation links'),
  ('core.iam.impersonate', 'iam', 'session', 'impersonate', 'Temporarily impersonate an active tenant user with mandatory reason'),
  ('core.iam.sessions.manage', 'iam', 'session', 'manage', 'View and revoke active tenant user sessions'),
  ('core.admin.users.read', 'admin', 'users', 'read', 'List organization units, users, and tenant memberships'),
  ('core.admin.users.manage', 'admin', 'users', 'manage', 'Create or update organization units, users, memberships, and role assignments'),
  ('core.admin.roles.read', 'admin', 'roles', 'read', 'Inspect roles, permission catalog, and run access diagnostics'),
  ('core.admin.roles.manage', 'admin', 'roles', 'manage', 'Create or update tenant roles, branch scopes, and access rules'),
  ('core.admin.workflows.manage', 'admin', 'workflows', 'manage', 'Manage live approval policies and workflow configurations'),
  ('core.admin.config.manage', 'admin', 'config', 'manage', 'Manage dynamic configs, feature flags, and vault secret metadata'),
  ('core.admin.audit.read', 'admin', 'audit', 'read', 'View immutable tenant audit logs and impersonation trails'),
  ('core.admin.jobs.manage', 'admin', 'jobs', 'manage', 'Monitor, retry, and cancel tenant background jobs')
ON CONFLICT (code) DO NOTHING;
