-- BASELINE VISUAL REFERENCE ONLY (exported from drawdb-mcp, ERD v0.1 Revisi 3 - 22 tables)
-- NOT a production-ready migration. See docs/blueprint/ERD_V0_1.md sections 5-6 for schema qualification, RLS,
-- composite tenant-safe FKs, NULLS NOT DISTINCT / partial / lower() unique indexes, partitioning, ltree, TEXT[],
-- GENERATED ALWAYS AS IDENTITY, triggers, and retention jobs.

CREATE TABLE IF NOT EXISTS "core.users" (
	"id" UUID NOT NULL DEFAULT core.uuidv7(),
	-- SQL: unique lower(email) WHERE deleted_at IS NULL
	"email" TEXT NOT NULL,
	-- Redacted in audit_logs
	"password_hash" TEXT NOT NULL,
	"display_name" TEXT NOT NULL,
	"phone" TEXT,
	-- bio / catatan profil global
	"description" TEXT,
	"avatar_url" TEXT,
	"locale" TEXT NOT NULL DEFAULT 'id-ID',
	"timezone" TEXT NOT NULL DEFAULT 'Asia/Jakarta',
	"is_active" BOOLEAN NOT NULL DEFAULT true,
	"email_verified_at" TIMESTAMPTZ,
	"last_login_at" TIMESTAMPTZ,
	"version" BIGINT NOT NULL DEFAULT 1,
	"created_at" TIMESTAMPTZ NOT NULL DEFAULT now(),
	"updated_at" TIMESTAMPTZ NOT NULL DEFAULT now(),
	"deleted_at" TIMESTAMPTZ,
	PRIMARY KEY("id")
);

COMMENT ON TABLE "core.users" IS 'NO RLS (global identity). SQL: UNIQUE (lower(email)) WHERE deleted_at IS NULL. Audit redacts password_hash.';
COMMENT ON COLUMN "core.users"."email" IS 'SQL: unique lower(email) WHERE deleted_at IS NULL';
COMMENT ON COLUMN "core.users"."password_hash" IS 'Redacted in audit_logs';
COMMENT ON COLUMN "core.users"."description" IS 'bio / catatan profil global';
CREATE UNIQUE INDEX "uq_users_email_active"
ON "core.users" ("email");

CREATE TABLE IF NOT EXISTS "core.sessions" (
	"id" UUID NOT NULL DEFAULT core.uuidv7(),
	"user_id" UUID NOT NULL,
	"active_tenant_id" UUID,
	"token_hash" TEXT NOT NULL UNIQUE,
	"refresh_token_hash" TEXT UNIQUE,
	"user_agent" TEXT,
	"ip_address" INET,
	"last_seen_at" TIMESTAMPTZ,
	"expires_at" TIMESTAMPTZ NOT NULL,
	"revoked_at" TIMESTAMPTZ,
	"created_at" TIMESTAMPTZ NOT NULL DEFAULT now(),
	PRIMARY KEY("id")
);

COMMENT ON TABLE "core.sessions" IS 'NO RLS (Kernel Authn). active_tenant_id validated against active membership.';
CREATE INDEX "idx_sessions_user_id"
ON "core.sessions" ("user_id");
CREATE INDEX "idx_sessions_active_tenant_id"
ON "core.sessions" ("active_tenant_id");

CREATE TABLE IF NOT EXISTS "core.auth_tokens" (
	"id" UUID NOT NULL DEFAULT core.uuidv7(),
	"user_id" UUID NOT NULL,
	-- nullable, used for invite
	"tenant_id" UUID,
	"purpose" TEXT NOT NULL CHECK(purpose IN ('email_verify','password_reset','invite')),
	"token_hash" TEXT NOT NULL UNIQUE,
	"expires_at" TIMESTAMPTZ NOT NULL,
	"consumed_at" TIMESTAMPTZ,
	"created_at" TIMESTAMPTZ NOT NULL DEFAULT now(),
	"created_by" UUID,
	PRIMARY KEY("id")
);

COMMENT ON TABLE "core.auth_tokens" IS 'NO RLS. One-time tokens (email_verify|password_reset|invite); only token_hash stored.';
COMMENT ON COLUMN "core.auth_tokens"."tenant_id" IS 'nullable, used for invite';
CREATE INDEX "idx_auth_tokens_user_id"
ON "core.auth_tokens" ("user_id");

CREATE TABLE IF NOT EXISTS "core.tenants" (
	"id" UUID NOT NULL DEFAULT core.uuidv7(),
	-- SQL: unique lower(slug) WHERE deleted_at IS NULL
	"slug" TEXT NOT NULL CHECK(slug ~ '^[a-z0-9][a-z0-9-]{1,62}$'),
	"name" TEXT NOT NULL,
	"status" TEXT NOT NULL DEFAULT 'active' CHECK(status IN ('active','suspended')),
	-- Per-tenant --ygg-* theme tokens
	"theme_tokens" JSONB,
	"version" BIGINT NOT NULL DEFAULT 1,
	"created_at" TIMESTAMPTZ NOT NULL DEFAULT now(),
	"updated_at" TIMESTAMPTZ NOT NULL DEFAULT now(),
	"created_by" UUID,
	"updated_by" UUID,
	"deleted_at" TIMESTAMPTZ,
	PRIMARY KEY("id")
);

COMMENT ON TABLE "core.tenants" IS 'RLS: ENABLE + FORCE via core.is_tenant_member(id) SECURITY DEFINER. SQL: UNIQUE (lower(slug)) WHERE deleted_at IS NULL.';
COMMENT ON COLUMN "core.tenants"."slug" IS 'SQL: unique lower(slug) WHERE deleted_at IS NULL';
COMMENT ON COLUMN "core.tenants"."theme_tokens" IS 'Per-tenant --ygg-* theme tokens';
CREATE UNIQUE INDEX "uq_tenants_slug_active"
ON "core.tenants" ("slug");

CREATE TABLE IF NOT EXISTS "core.org_units" (
	"id" UUID NOT NULL DEFAULT core.uuidv7(),
	"tenant_id" UUID NOT NULL,
	"parent_id" UUID,
	"kind" TEXT NOT NULL CHECK(kind IN ('company','branch','division','department')),
	"code" TEXT NOT NULL,
	"name" TEXT NOT NULL,
	"description" TEXT,
	-- SQL: LTREE NOT NULL + GiST index; maintained by trigger
	"path" TEXT NOT NULL,
	"version" BIGINT NOT NULL DEFAULT 1,
	"created_at" TIMESTAMPTZ NOT NULL DEFAULT now(),
	"updated_at" TIMESTAMPTZ NOT NULL DEFAULT now(),
	"created_by" UUID,
	"updated_by" UUID,
	"deleted_at" TIMESTAMPTZ,
	PRIMARY KEY("id")
);

COMMENT ON TABLE "core.org_units" IS 'RLS: ENABLE + FORCE. ltree path maintained by trigger core.org_units_maintain_path(). Composite FK: (tenant_id, parent_id).';
COMMENT ON COLUMN "core.org_units"."path" IS 'SQL: LTREE NOT NULL + GiST index; maintained by trigger';
CREATE UNIQUE INDEX "uq_org_units_tenant_id"
ON "core.org_units" ("tenant_id", "id");
CREATE UNIQUE INDEX "uq_org_units_tenant_code_active"
ON "core.org_units" ("tenant_id", "code");
CREATE INDEX "idx_org_units_tenant_parent"
ON "core.org_units" ("tenant_id", "parent_id");

CREATE TABLE IF NOT EXISTS "core.service_accounts" (
	"id" UUID NOT NULL DEFAULT core.uuidv7(),
	"tenant_id" UUID NOT NULL,
	"name" TEXT NOT NULL,
	"description" TEXT,
	-- SQL: TEXT[] NOT NULL DEFAULT '{}' + GIN index (Cedar roles)
	"roles" TEXT NOT NULL,
	"is_active" BOOLEAN NOT NULL DEFAULT true,
	"version" BIGINT NOT NULL DEFAULT 1,
	"created_at" TIMESTAMPTZ NOT NULL DEFAULT now(),
	"updated_at" TIMESTAMPTZ NOT NULL DEFAULT now(),
	"created_by" UUID,
	"updated_by" UUID,
	"deleted_at" TIMESTAMPTZ,
	PRIMARY KEY("id")
);

COMMENT ON TABLE "core.service_accounts" IS 'RLS: ENABLE + FORCE. Non-human principal (ServiceAccount). Partial unique: (tenant_id, name) WHERE deleted_at IS NULL.';
COMMENT ON COLUMN "core.service_accounts"."roles" IS 'SQL: TEXT[] NOT NULL DEFAULT ''{}'' + GIN index (Cedar roles)';
CREATE UNIQUE INDEX "uq_service_accounts_tenant_id"
ON "core.service_accounts" ("tenant_id", "id");
CREATE UNIQUE INDEX "uq_service_accounts_tenant_name_active"
ON "core.service_accounts" ("tenant_id", "name");

CREATE TABLE IF NOT EXISTS "core.api_keys" (
	"id" UUID NOT NULL DEFAULT core.uuidv7(),
	"tenant_id" UUID NOT NULL,
	"service_account_id" UUID NOT NULL,
	"name" TEXT NOT NULL,
	-- shown in UI, e.g. ygg_live_ab12
	"key_prefix" TEXT NOT NULL,
	"key_hash" TEXT NOT NULL UNIQUE,
	-- SQL: TEXT[] NOT NULL DEFAULT '{}' + GIN index (API scopes)
	"scopes" TEXT NOT NULL,
	"expires_at" TIMESTAMPTZ,
	"last_used_at" TIMESTAMPTZ,
	"revoked_at" TIMESTAMPTZ,
	"created_at" TIMESTAMPTZ NOT NULL DEFAULT now(),
	"created_by" UUID,
	PRIMARY KEY("id")
);

COMMENT ON TABLE "core.api_keys" IS 'RLS: ENABLE + FORCE. Only key_hash stored. Composite FK: (tenant_id, service_account_id) -> service_accounts(tenant_id, id).';
COMMENT ON COLUMN "core.api_keys"."key_prefix" IS 'shown in UI, e.g. ygg_live_ab12';
COMMENT ON COLUMN "core.api_keys"."scopes" IS 'SQL: TEXT[] NOT NULL DEFAULT ''{}'' + GIN index (API scopes)';
CREATE INDEX "idx_api_keys_tenant_service_account"
ON "core.api_keys" ("tenant_id", "service_account_id");

CREATE TABLE IF NOT EXISTS "core.tenant_memberships" (
	"id" UUID NOT NULL DEFAULT core.uuidv7(),
	"tenant_id" UUID NOT NULL,
	"user_id" UUID NOT NULL,
	"default_org_unit_id" UUID,
	"job_title" TEXT,
	-- catatan peran/jabatan di tenant
	"description" TEXT,
	-- SQL: TEXT[] NOT NULL DEFAULT '{}' + GIN index (1-hop Cedar roles)
	"roles" TEXT NOT NULL,
	"status" TEXT NOT NULL DEFAULT 'active' CHECK(status IN ('active','invited','disabled')),
	"version" BIGINT NOT NULL DEFAULT 1,
	"created_at" TIMESTAMPTZ NOT NULL DEFAULT now(),
	"updated_at" TIMESTAMPTZ NOT NULL DEFAULT now(),
	"created_by" UUID,
	"updated_by" UUID,
	"deleted_at" TIMESTAMPTZ,
	PRIMARY KEY("id")
);

COMMENT ON TABLE "core.tenant_memberships" IS 'RLS: ENABLE + FORCE. Business actor for app modules. Partial unique: (tenant_id, user_id) WHERE deleted_at IS NULL.';
COMMENT ON COLUMN "core.tenant_memberships"."description" IS 'catatan peran/jabatan di tenant';
COMMENT ON COLUMN "core.tenant_memberships"."roles" IS 'SQL: TEXT[] NOT NULL DEFAULT ''{}'' + GIN index (1-hop Cedar roles)';
CREATE UNIQUE INDEX "uq_tenant_memberships_tenant_id"
ON "core.tenant_memberships" ("tenant_id", "id");
CREATE UNIQUE INDEX "uq_tenant_memberships_active"
ON "core.tenant_memberships" ("tenant_id", "user_id");
CREATE INDEX "idx_tenant_memberships_user_id"
ON "core.tenant_memberships" ("user_id");
CREATE INDEX "idx_tenant_memberships_tenant_org_unit"
ON "core.tenant_memberships" ("tenant_id", "default_org_unit_id");

CREATE TABLE IF NOT EXISTS "core.groups" (
	"id" UUID NOT NULL DEFAULT core.uuidv7(),
	"tenant_id" UUID NOT NULL,
	"org_unit_id" UUID,
	"code" TEXT NOT NULL,
	"name" TEXT NOT NULL,
	"description" TEXT,
	-- SQL: TEXT[] NOT NULL DEFAULT '{}' + GIN index (group-level Cedar roles)
	"roles" TEXT NOT NULL,
	"version" BIGINT NOT NULL DEFAULT 1,
	"created_at" TIMESTAMPTZ NOT NULL DEFAULT now(),
	"updated_at" TIMESTAMPTZ NOT NULL DEFAULT now(),
	"created_by" UUID,
	"updated_by" UUID,
	"deleted_at" TIMESTAMPTZ,
	PRIMARY KEY("id")
);

COMMENT ON TABLE "core.groups" IS 'RLS: ENABLE + FORCE. Functional groups across branches. Composite FK: (tenant_id, org_unit_id) -> org_units(tenant_id, id).';
COMMENT ON COLUMN "core.groups"."roles" IS 'SQL: TEXT[] NOT NULL DEFAULT ''{}'' + GIN index (group-level Cedar roles)';
CREATE UNIQUE INDEX "uq_groups_tenant_id"
ON "core.groups" ("tenant_id", "id");
CREATE UNIQUE INDEX "uq_groups_tenant_code_active"
ON "core.groups" ("tenant_id", "code");
CREATE INDEX "idx_groups_tenant_org_unit"
ON "core.groups" ("tenant_id", "org_unit_id");

CREATE TABLE IF NOT EXISTS "core.group_members" (
	"id" UUID NOT NULL DEFAULT core.uuidv7(),
	"tenant_id" UUID NOT NULL,
	"group_id" UUID NOT NULL,
	"membership_id" UUID NOT NULL,
	"role_in_group" TEXT NOT NULL DEFAULT 'member' CHECK(role_in_group IN ('lead','member')),
	"version" BIGINT NOT NULL DEFAULT 1,
	"created_at" TIMESTAMPTZ NOT NULL DEFAULT now(),
	"updated_at" TIMESTAMPTZ NOT NULL DEFAULT now(),
	"created_by" UUID,
	"updated_by" UUID,
	"deleted_at" TIMESTAMPTZ,
	PRIMARY KEY("id")
);

COMMENT ON TABLE "core.group_members" IS 'RLS: ENABLE + FORCE. N:M memberships <-> groups. role_in_group is team lead/member. Composite FKs to groups & memberships.';
CREATE UNIQUE INDEX "uq_group_members_active"
ON "core.group_members" ("tenant_id", "group_id", "membership_id");
CREATE INDEX "idx_group_members_tenant_membership"
ON "core.group_members" ("tenant_id", "membership_id");

CREATE TABLE IF NOT EXISTS "core.roles" (
	"id" UUID NOT NULL DEFAULT core.uuidv7(),
	-- NULL = system role
	"tenant_id" UUID,
	-- SQL: UNIQUE NULLS NOT DISTINCT (tenant_id, code) WHERE deleted_at IS NULL
	"code" TEXT NOT NULL,
	"name" TEXT NOT NULL,
	"description" TEXT,
	"is_system" BOOLEAN NOT NULL DEFAULT false,
	-- SQL: TEXT[] NOT NULL DEFAULT '{}' + GIN index (references core.permissions.code)
	"permission_codes" TEXT NOT NULL,
	"version" BIGINT NOT NULL DEFAULT 1,
	"created_at" TIMESTAMPTZ NOT NULL DEFAULT now(),
	"updated_at" TIMESTAMPTZ NOT NULL DEFAULT now(),
	"created_by" UUID,
	"updated_by" UUID,
	"deleted_at" TIMESTAMPTZ,
	PRIMARY KEY("id")
);

COMMENT ON TABLE "core.roles" IS 'RLS: ENABLE + FORCE (tenant_id IS NULL OR tenant_id = current_tenant). Catalog of system & custom roles; syncs to cedar_policies.';
COMMENT ON COLUMN "core.roles"."tenant_id" IS 'NULL = system role';
COMMENT ON COLUMN "core.roles"."code" IS 'SQL: UNIQUE NULLS NOT DISTINCT (tenant_id, code) WHERE deleted_at IS NULL';
COMMENT ON COLUMN "core.roles"."permission_codes" IS 'SQL: TEXT[] NOT NULL DEFAULT ''{}'' + GIN index (references core.permissions.code)';
CREATE UNIQUE INDEX "uq_roles_tenant_code_active"
ON "core.roles" ("tenant_id", "code");

CREATE TABLE IF NOT EXISTS "core.permissions" (
	-- e.g. helpdesk.ticket.create
	"code" TEXT NOT NULL,
	-- core|app_helpdesk
	"module" TEXT NOT NULL,
	-- ticket|user|org_unit
	"resource" TEXT NOT NULL,
	-- read|create|update|delete|approve
	"action" TEXT NOT NULL,
	"description" TEXT NOT NULL,
	"created_at" TIMESTAMPTZ NOT NULL DEFAULT now(),
	PRIMARY KEY("code")
);

COMMENT ON TABLE "core.permissions" IS 'NO RLS. Global master catalog of module actions (e.g. helpdesk.ticket.create), populated by module seeders.';
COMMENT ON COLUMN "core.permissions"."code" IS 'e.g. helpdesk.ticket.create';
COMMENT ON COLUMN "core.permissions"."module" IS 'core|app_helpdesk';
COMMENT ON COLUMN "core.permissions"."resource" IS 'ticket|user|org_unit';
COMMENT ON COLUMN "core.permissions"."action" IS 'read|create|update|delete|approve';
CREATE INDEX "idx_permissions_module_resource"
ON "core.permissions" ("module", "resource");

CREATE TABLE IF NOT EXISTS "core.cedar_policies" (
	"id" UUID NOT NULL DEFAULT core.uuidv7(),
	-- NULL = global policy
	"tenant_id" UUID,
	"policy_id" TEXT NOT NULL,
	"name" TEXT NOT NULL,
	"description" TEXT,
	"cedar_text" TEXT NOT NULL,
	"is_active" BOOLEAN NOT NULL DEFAULT true,
	"version" BIGINT NOT NULL DEFAULT 1,
	"created_at" TIMESTAMPTZ NOT NULL DEFAULT now(),
	"updated_at" TIMESTAMPTZ NOT NULL DEFAULT now(),
	"created_by" UUID,
	"updated_by" UUID,
	"deleted_at" TIMESTAMPTZ,
	PRIMARY KEY("id")
);

COMMENT ON TABLE "core.cedar_policies" IS 'RLS: ENABLE + FORCE (tenant_id IS NULL OR tenant_id = current_tenant). SQL: UNIQUE NULLS NOT DISTINCT (tenant_id, policy_id).';
COMMENT ON COLUMN "core.cedar_policies"."tenant_id" IS 'NULL = global policy';
CREATE UNIQUE INDEX "uq_cedar_policies_tenant_policy_active"
ON "core.cedar_policies" ("tenant_id", "policy_id");
CREATE INDEX "idx_cedar_policies_tenant_active"
ON "core.cedar_policies" ("tenant_id", "is_active");

CREATE TABLE IF NOT EXISTS "core.files" (
	"id" UUID NOT NULL DEFAULT core.uuidv7(),
	"tenant_id" UUID NOT NULL,
	"storage_driver" TEXT NOT NULL,
	"object_key" TEXT NOT NULL,
	"filename" TEXT NOT NULL,
	"mime_type" TEXT NOT NULL,
	"size_bytes" BIGINT NOT NULL,
	"sha256" TEXT NOT NULL,
	"version" BIGINT NOT NULL DEFAULT 1,
	"created_at" TIMESTAMPTZ NOT NULL DEFAULT now(),
	"updated_at" TIMESTAMPTZ NOT NULL DEFAULT now(),
	"created_by" UUID,
	"updated_by" UUID,
	"deleted_at" TIMESTAMPTZ,
	PRIMARY KEY("id")
);

COMMENT ON TABLE "core.files" IS 'RLS: ENABLE + FORCE (tenant_id). File metadata; binary stored via StorageDriver.';
CREATE UNIQUE INDEX "uq_files_tenant_id"
ON "core.files" ("tenant_id", "id");
CREATE UNIQUE INDEX "uq_files_tenant_object_key"
ON "core.files" ("tenant_id", "object_key");

CREATE TABLE IF NOT EXISTS "core.sequences" (
	"id" UUID NOT NULL DEFAULT core.uuidv7(),
	"tenant_id" UUID NOT NULL,
	"org_unit_id" UUID,
	-- e.g. helpdesk.ticket:2026
	"scope_key" TEXT NOT NULL,
	-- e.g. TKT-2026-
	"prefix" TEXT NOT NULL,
	"current_value" BIGINT NOT NULL DEFAULT 0,
	"pad_length" INT NOT NULL DEFAULT 6,
	"created_at" TIMESTAMPTZ NOT NULL DEFAULT now(),
	"updated_at" TIMESTAMPTZ NOT NULL DEFAULT now(),
	PRIMARY KEY("id")
);

COMMENT ON TABLE "core.sequences" IS 'RLS: ENABLE + FORCE (tenant_id). Atomic counter. SQL: UNIQUE NULLS NOT DISTINCT (tenant_id, org_unit_id, scope_key).';
COMMENT ON COLUMN "core.sequences"."scope_key" IS 'e.g. helpdesk.ticket:2026';
COMMENT ON COLUMN "core.sequences"."prefix" IS 'e.g. TKT-2026-';
CREATE UNIQUE INDEX "uq_sequences_tenant_org_scope"
ON "core.sequences" ("tenant_id", "org_unit_id", "scope_key");
CREATE INDEX "idx_sequences_tenant_org_unit"
ON "core.sequences" ("tenant_id", "org_unit_id");

CREATE TABLE IF NOT EXISTS "core.reference_registry" (
	"id" UUID NOT NULL DEFAULT core.uuidv7(),
	"tenant_id" UUID NOT NULL,
	"source_module" TEXT NOT NULL,
	"source_entity" TEXT NOT NULL,
	"source_id" UUID NOT NULL,
	"target_entity" TEXT NOT NULL,
	"target_id" UUID NOT NULL,
	"created_at" TIMESTAMPTZ NOT NULL DEFAULT now(),
	PRIMARY KEY("id")
);

COMMENT ON TABLE "core.reference_registry" IS 'RLS: ENABLE + FORCE (tenant_id). Cross-module dependency registry blocking hard delete.';
CREATE UNIQUE INDEX "uq_ref_registry_link"
ON "core.reference_registry" ("tenant_id", "source_entity", "source_id", "target_entity", "target_id");
CREATE INDEX "idx_ref_registry_target"
ON "core.reference_registry" ("tenant_id", "target_entity", "target_id");

CREATE TABLE IF NOT EXISTS "core.outbox_events" (
	"id" UUID NOT NULL DEFAULT core.uuidv7(),
	"tenant_id" UUID NOT NULL,
	"topic" TEXT NOT NULL,
	"idempotency_key" TEXT NOT NULL,
	"payload" BYTEA NOT NULL,
	"trace_id" TEXT,
	"status" TEXT NOT NULL DEFAULT 'pending' CHECK(status IN ('pending','published','dead_letter')),
	"attempts" INT NOT NULL DEFAULT 0,
	"next_attempt_at" TIMESTAMPTZ NOT NULL DEFAULT now(),
	"last_error" TEXT,
	"published_at" TIMESTAMPTZ,
	"created_at" TIMESTAMPTZ NOT NULL DEFAULT now(),
	PRIMARY KEY("id")
);

COMMENT ON TABLE "core.outbox_events" IS 'RLS: ENABLE + FORCE (tenant_id). Transactional outbox with retry/backoff & dead_letter.';
CREATE UNIQUE INDEX "uq_outbox_tenant_idempotency"
ON "core.outbox_events" ("tenant_id", "idempotency_key");
CREATE INDEX "idx_outbox_unpublished"
ON "core.outbox_events" ("status", "next_attempt_at", "created_at");

CREATE TABLE IF NOT EXISTS "core.audit_logs" (
	-- SQL: BIGINT GENERATED ALWAYS AS IDENTITY; PK (seq, created_at)
	"seq" BIGINT NOT NULL GENERATED BY DEFAULT AS IDENTITY,
	"id" UUID NOT NULL DEFAULT core.uuidv7(),
	"tenant_id" UUID,
	"user_id" UUID,
	"principal_type" TEXT NOT NULL CHECK(principal_type IN ('User','ServiceAccount','System')),
	"trace_id" TEXT,
	"schema_name" TEXT NOT NULL,
	"table_name" TEXT NOT NULL,
	"record_id" UUID,
	"action" TEXT NOT NULL CHECK(action IN ('INSERT','UPDATE','DELETE')),
	"old_data" JSONB,
	"new_data" JSONB,
	-- partition key
	"created_at" TIMESTAMPTZ NOT NULL DEFAULT now(),
	PRIMARY KEY("seq")
);

COMMENT ON TABLE "core.audit_logs" IS 'RLS: ENABLE + FORCE. Written by ygg_audit_writer (BYPASSRLS). SQL: PARTITION BY RANGE (created_at), PK (seq, created_at).';
COMMENT ON COLUMN "core.audit_logs"."seq" IS 'SQL: BIGINT GENERATED ALWAYS AS IDENTITY; PK (seq, created_at)';
COMMENT ON COLUMN "core.audit_logs"."created_at" IS 'partition key';
CREATE INDEX "idx_audit_logs_tenant_created"
ON "core.audit_logs" ("tenant_id", "created_at");

CREATE TABLE IF NOT EXISTS "core.seeder_history" (
	"id" UUID NOT NULL DEFAULT core.uuidv7(),
	"seeder_key" TEXT NOT NULL,
	-- nullable = global seeder
	"tenant_id" UUID,
	"checksum" TEXT NOT NULL,
	"applied_at" TIMESTAMPTZ NOT NULL DEFAULT now(),
	PRIMARY KEY("id")
);

COMMENT ON TABLE "core.seeder_history" IS 'NO RLS. Idempotent seeder registry; tenant_id NULL = global. SQL: UNIQUE NULLS NOT DISTINCT (seeder_key, tenant_id).';
COMMENT ON COLUMN "core.seeder_history"."tenant_id" IS 'nullable = global seeder';
CREATE UNIQUE INDEX "uq_seeder_history_key_tenant"
ON "core.seeder_history" ("seeder_key", "tenant_id");

CREATE TABLE IF NOT EXISTS "app_helpdesk.tickets" (
	"id" UUID NOT NULL DEFAULT core.uuidv7(),
	"tenant_id" UUID NOT NULL,
	"org_unit_id" UUID NOT NULL,
	-- Generated via SequenceService
	"ticket_no" TEXT NOT NULL,
	"title" TEXT NOT NULL,
	"description" TEXT,
	"status" TEXT NOT NULL DEFAULT 'open' CHECK(status IN ('open','in_progress','resolved','closed')),
	"priority" INT NOT NULL DEFAULT 3,
	-- int64 minor currency units
	"estimated_cost_minor" BIGINT NOT NULL DEFAULT 0,
	-- ISO 4217
	"currency_code" CHAR(3) NOT NULL DEFAULT 'IDR',
	"requester_membership_id" UUID NOT NULL,
	"assignee_membership_id" UUID,
	"version" BIGINT NOT NULL DEFAULT 1,
	"created_at" TIMESTAMPTZ NOT NULL DEFAULT now(),
	"updated_at" TIMESTAMPTZ NOT NULL DEFAULT now(),
	"created_by" UUID,
	"updated_by" UUID,
	"deleted_at" TIMESTAMPTZ,
	PRIMARY KEY("id")
);

COMMENT ON TABLE "app_helpdesk.tickets" IS 'RLS: ENABLE + FORCE. Actors reference core.tenant_memberships via composite FK (tenant_id, *_membership_id).';
COMMENT ON COLUMN "app_helpdesk.tickets"."ticket_no" IS 'Generated via SequenceService';
COMMENT ON COLUMN "app_helpdesk.tickets"."estimated_cost_minor" IS 'int64 minor currency units';
COMMENT ON COLUMN "app_helpdesk.tickets"."currency_code" IS 'ISO 4217';
CREATE UNIQUE INDEX "uq_tickets_tenant_id"
ON "app_helpdesk.tickets" ("tenant_id", "id");
CREATE UNIQUE INDEX "uq_tickets_tenant_no_active"
ON "app_helpdesk.tickets" ("tenant_id", "ticket_no");
CREATE INDEX "idx_tickets_tenant_status"
ON "app_helpdesk.tickets" ("tenant_id", "status");
CREATE INDEX "idx_tickets_tenant_org_unit"
ON "app_helpdesk.tickets" ("tenant_id", "org_unit_id");
CREATE INDEX "idx_tickets_tenant_requester"
ON "app_helpdesk.tickets" ("tenant_id", "requester_membership_id");
CREATE INDEX "idx_tickets_tenant_assignee"
ON "app_helpdesk.tickets" ("tenant_id", "assignee_membership_id");

CREATE TABLE IF NOT EXISTS "app_helpdesk.ticket_comments" (
	"id" UUID NOT NULL DEFAULT core.uuidv7(),
	"tenant_id" UUID NOT NULL,
	"ticket_id" UUID NOT NULL,
	"author_membership_id" UUID NOT NULL,
	"body" TEXT NOT NULL,
	"version" BIGINT NOT NULL DEFAULT 1,
	"created_at" TIMESTAMPTZ NOT NULL DEFAULT now(),
	"updated_at" TIMESTAMPTZ NOT NULL DEFAULT now(),
	"created_by" UUID,
	"updated_by" UUID,
	"deleted_at" TIMESTAMPTZ,
	PRIMARY KEY("id")
);

COMMENT ON TABLE "app_helpdesk.ticket_comments" IS 'RLS: ENABLE + FORCE. Composite FKs: (tenant_id, ticket_id) -> tickets & (tenant_id, author_membership_id) -> memberships.';
CREATE INDEX "idx_ticket_comments_tenant_ticket"
ON "app_helpdesk.ticket_comments" ("tenant_id", "ticket_id");
CREATE INDEX "idx_ticket_comments_tenant_author"
ON "app_helpdesk.ticket_comments" ("tenant_id", "author_membership_id");

CREATE TABLE IF NOT EXISTS "app_helpdesk.ticket_attachments" (
	"id" UUID NOT NULL DEFAULT core.uuidv7(),
	"tenant_id" UUID NOT NULL,
	"ticket_id" UUID NOT NULL,
	"file_id" UUID NOT NULL,
	"created_at" TIMESTAMPTZ NOT NULL DEFAULT now(),
	"created_by" UUID,
	"deleted_at" TIMESTAMPTZ,
	PRIMARY KEY("id")
);

COMMENT ON TABLE "app_helpdesk.ticket_attachments" IS 'RLS: ENABLE + FORCE. Multi-file attachments per ticket. Composite FKs to tickets & core.files.';
CREATE UNIQUE INDEX "uq_ticket_attachments_active"
ON "app_helpdesk.ticket_attachments" ("tenant_id", "ticket_id", "file_id");
CREATE INDEX "idx_ticket_attachments_tenant_file"
ON "app_helpdesk.ticket_attachments" ("tenant_id", "file_id");
ALTER TABLE "core.sessions"
ADD FOREIGN KEY("user_id") REFERENCES "core.users"("id")
ON UPDATE NO ACTION ON DELETE RESTRICT;
ALTER TABLE "core.sessions"
ADD FOREIGN KEY("active_tenant_id") REFERENCES "core.tenants"("id")
ON UPDATE NO ACTION ON DELETE RESTRICT;
ALTER TABLE "core.auth_tokens"
ADD FOREIGN KEY("user_id") REFERENCES "core.users"("id")
ON UPDATE NO ACTION ON DELETE RESTRICT;
ALTER TABLE "core.auth_tokens"
ADD FOREIGN KEY("tenant_id") REFERENCES "core.tenants"("id")
ON UPDATE NO ACTION ON DELETE RESTRICT;
ALTER TABLE "core.tenant_memberships"
ADD FOREIGN KEY("user_id") REFERENCES "core.users"("id")
ON UPDATE NO ACTION ON DELETE RESTRICT;
ALTER TABLE "core.org_units"
ADD FOREIGN KEY("tenant_id") REFERENCES "core.tenants"("id")
ON UPDATE NO ACTION ON DELETE RESTRICT;
ALTER TABLE "core.org_units"
ADD FOREIGN KEY("parent_id") REFERENCES "core.org_units"("id")
ON UPDATE NO ACTION ON DELETE RESTRICT;
ALTER TABLE "core.service_accounts"
ADD FOREIGN KEY("tenant_id") REFERENCES "core.tenants"("id")
ON UPDATE NO ACTION ON DELETE RESTRICT;
ALTER TABLE "core.api_keys"
ADD FOREIGN KEY("service_account_id") REFERENCES "core.service_accounts"("id")
ON UPDATE NO ACTION ON DELETE RESTRICT;
ALTER TABLE "core.tenant_memberships"
ADD FOREIGN KEY("tenant_id") REFERENCES "core.tenants"("id")
ON UPDATE NO ACTION ON DELETE RESTRICT;
ALTER TABLE "core.tenant_memberships"
ADD FOREIGN KEY("default_org_unit_id") REFERENCES "core.org_units"("id")
ON UPDATE NO ACTION ON DELETE RESTRICT;
ALTER TABLE "core.groups"
ADD FOREIGN KEY("tenant_id") REFERENCES "core.tenants"("id")
ON UPDATE NO ACTION ON DELETE RESTRICT;
ALTER TABLE "core.groups"
ADD FOREIGN KEY("org_unit_id") REFERENCES "core.org_units"("id")
ON UPDATE NO ACTION ON DELETE RESTRICT;
ALTER TABLE "core.group_members"
ADD FOREIGN KEY("group_id") REFERENCES "core.groups"("id")
ON UPDATE NO ACTION ON DELETE RESTRICT;
ALTER TABLE "core.group_members"
ADD FOREIGN KEY("membership_id") REFERENCES "core.tenant_memberships"("id")
ON UPDATE NO ACTION ON DELETE RESTRICT;
ALTER TABLE "core.roles"
ADD FOREIGN KEY("tenant_id") REFERENCES "core.tenants"("id")
ON UPDATE NO ACTION ON DELETE RESTRICT;
ALTER TABLE "core.cedar_policies"
ADD FOREIGN KEY("tenant_id") REFERENCES "core.tenants"("id")
ON UPDATE NO ACTION ON DELETE RESTRICT;
ALTER TABLE "core.sequences"
ADD FOREIGN KEY("org_unit_id") REFERENCES "core.org_units"("id")
ON UPDATE NO ACTION ON DELETE RESTRICT;
ALTER TABLE "app_helpdesk.tickets"
ADD FOREIGN KEY("org_unit_id") REFERENCES "core.org_units"("id")
ON UPDATE NO ACTION ON DELETE RESTRICT;
ALTER TABLE "app_helpdesk.tickets"
ADD FOREIGN KEY("requester_membership_id") REFERENCES "core.tenant_memberships"("id")
ON UPDATE NO ACTION ON DELETE RESTRICT;
ALTER TABLE "app_helpdesk.tickets"
ADD FOREIGN KEY("assignee_membership_id") REFERENCES "core.tenant_memberships"("id")
ON UPDATE NO ACTION ON DELETE RESTRICT;
ALTER TABLE "app_helpdesk.ticket_comments"
ADD FOREIGN KEY("ticket_id") REFERENCES "app_helpdesk.tickets"("id")
ON UPDATE NO ACTION ON DELETE RESTRICT;
ALTER TABLE "app_helpdesk.ticket_comments"
ADD FOREIGN KEY("author_membership_id") REFERENCES "core.tenant_memberships"("id")
ON UPDATE NO ACTION ON DELETE RESTRICT;
ALTER TABLE "app_helpdesk.ticket_attachments"
ADD FOREIGN KEY("ticket_id") REFERENCES "app_helpdesk.tickets"("id")
ON UPDATE NO ACTION ON DELETE RESTRICT;
ALTER TABLE "app_helpdesk.ticket_attachments"
ADD FOREIGN KEY("file_id") REFERENCES "core.files"("id")
ON UPDATE NO ACTION ON DELETE RESTRICT;
