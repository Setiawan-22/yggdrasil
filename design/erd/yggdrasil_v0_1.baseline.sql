-- BASELINE VISUAL REFERENCE ONLY (exported from drawdb-mcp)
-- NOT a production-ready migration. Requires manual schema qualification, RLS, partial unique indexes, ltree, TEXT[], GENERATED ALWAYS AS IDENTITY, and triggers.

CREATE TABLE IF NOT EXISTS "core.tenants" (
	"id" UUID NOT NULL DEFAULT core.uuidv7(),
	-- SQL: partial unique index WHERE deleted_at IS NULL
	"slug" TEXT NOT NULL,
	"name" TEXT NOT NULL,
	"status" TEXT NOT NULL DEFAULT 'active' CHECK(status IN ('active','suspended')),
	-- Per-tenant --ygg-* theme tokens
	"theme_tokens" JSONB,
	"version" BIGINT NOT NULL DEFAULT 1,
	"created_at" TIMESTAMPTZ NOT NULL DEFAULT now(),
	"updated_at" TIMESTAMPTZ NOT NULL DEFAULT now(),
	"deleted_at" TIMESTAMPTZ,
	PRIMARY KEY("id")
);

COMMENT ON TABLE "core.tenants" IS 'RLS: ENABLE + FORCE (read by membership/admin). Partial unique index needed in SQL: (slug) WHERE deleted_at IS NULL.';
COMMENT ON COLUMN "core.tenants"."slug" IS 'SQL: partial unique index WHERE deleted_at IS NULL';
COMMENT ON COLUMN "core.tenants"."theme_tokens" IS 'Per-tenant --ygg-* theme tokens';
CREATE UNIQUE INDEX "uq_tenants_slug_active"
ON "core.tenants" ("slug");

CREATE TABLE IF NOT EXISTS "core.users" (
	"id" UUID NOT NULL DEFAULT core.uuidv7(),
	-- SQL: partial unique index WHERE deleted_at IS NULL
	"email" TEXT NOT NULL,
	-- Redacted in audit_logs
	"password_hash" TEXT NOT NULL,
	"display_name" TEXT NOT NULL,
	"locale" TEXT NOT NULL DEFAULT 'id-ID',
	"timezone" TEXT NOT NULL DEFAULT 'Asia/Jakarta',
	"created_at" TIMESTAMPTZ NOT NULL DEFAULT now(),
	"updated_at" TIMESTAMPTZ NOT NULL DEFAULT now(),
	"deleted_at" TIMESTAMPTZ,
	PRIMARY KEY("id")
);

COMMENT ON TABLE "core.users" IS 'NO RLS (global identity). Audit trigger must redact password_hash. Partial unique index needed in SQL: (email) WHERE deleted_at IS NULL.';
COMMENT ON COLUMN "core.users"."email" IS 'SQL: partial unique index WHERE deleted_at IS NULL';
COMMENT ON COLUMN "core.users"."password_hash" IS 'Redacted in audit_logs';
CREATE UNIQUE INDEX "uq_users_email_active"
ON "core.users" ("email");

CREATE TABLE IF NOT EXISTS "core.tenant_memberships" (
	"id" UUID NOT NULL DEFAULT core.uuidv7(),
	"tenant_id" UUID NOT NULL,
	"user_id" UUID NOT NULL,
	"default_org_unit_id" UUID,
	-- SQL: TEXT[] (1-hop Cedar roles; array type not exposed in DrawDB MCP)
	"roles" TEXT NOT NULL,
	"status" TEXT NOT NULL DEFAULT 'active' CHECK(status IN ('active','invited','disabled')),
	"version" BIGINT NOT NULL DEFAULT 1,
	"created_at" TIMESTAMPTZ NOT NULL DEFAULT now(),
	"updated_at" TIMESTAMPTZ NOT NULL DEFAULT now(),
	"deleted_at" TIMESTAMPTZ,
	PRIMARY KEY("id")
);

COMMENT ON TABLE "core.tenant_memberships" IS 'RLS: ENABLE + FORCE (tenant_id = current_setting(''app.tenant_id'')). Partial unique index needed in SQL: (tenant_id, user_id) WHERE deleted_at IS NULL.';
COMMENT ON COLUMN "core.tenant_memberships"."roles" IS 'SQL: TEXT[] (1-hop Cedar roles; array type not exposed in DrawDB MCP)';
CREATE UNIQUE INDEX "uq_tenant_memberships_active"
ON "core.tenant_memberships" ("tenant_id", "user_id");

CREATE TABLE IF NOT EXISTS "core.org_units" (
	"id" UUID NOT NULL DEFAULT core.uuidv7(),
	"tenant_id" UUID NOT NULL,
	"parent_id" UUID,
	"kind" TEXT NOT NULL CHECK(kind IN ('company','branch','division')),
	"code" TEXT NOT NULL,
	"name" TEXT NOT NULL,
	-- SQL: LTREE NOT NULL + GiST index (ltree not natively in DrawDB)
	"path" TEXT NOT NULL,
	"version" BIGINT NOT NULL DEFAULT 1,
	"created_at" TIMESTAMPTZ NOT NULL DEFAULT now(),
	"updated_at" TIMESTAMPTZ NOT NULL DEFAULT now(),
	"deleted_at" TIMESTAMPTZ,
	PRIMARY KEY("id")
);

COMMENT ON TABLE "core.org_units" IS 'RLS: ENABLE + FORCE (tenant_id). Uses ltree + parent_id for tenant->company->branch hierarchy. Partial unique index needed in SQL: (tenant_id, code) WHERE deleted_at IS NULL.';
COMMENT ON COLUMN "core.org_units"."path" IS 'SQL: LTREE NOT NULL + GiST index (ltree not natively in DrawDB)';
CREATE UNIQUE INDEX "uq_org_units_tenant_code_active"
ON "core.org_units" ("tenant_id", "code");

CREATE TABLE IF NOT EXISTS "core.sessions" (
	"id" UUID NOT NULL DEFAULT core.uuidv7(),
	"user_id" UUID NOT NULL,
	"active_tenant_id" UUID,
	"token_hash" TEXT NOT NULL UNIQUE,
	"expires_at" TIMESTAMPTZ NOT NULL,
	"revoked_at" TIMESTAMPTZ,
	"created_at" TIMESTAMPTZ NOT NULL DEFAULT now(),
	PRIMARY KEY("id")
);

COMMENT ON TABLE "core.sessions" IS 'NO RLS (managed by Kernel Authn / WithinSystemTx).';
CREATE INDEX "idx_sessions_user_id"
ON "core.sessions" ("user_id");

CREATE TABLE IF NOT EXISTS "core.cedar_policies" (
	"id" UUID NOT NULL DEFAULT core.uuidv7(),
	-- NULL = global policy
	"tenant_id" UUID,
	"policy_id" TEXT NOT NULL UNIQUE,
	"cedar_text" TEXT NOT NULL,
	"is_active" BOOLEAN NOT NULL DEFAULT true,
	"version" BIGINT NOT NULL DEFAULT 1,
	"created_at" TIMESTAMPTZ NOT NULL DEFAULT now(),
	"updated_at" TIMESTAMPTZ NOT NULL DEFAULT now(),
	PRIMARY KEY("id")
);

COMMENT ON TABLE "core.cedar_policies" IS 'RLS: ENABLE + FORCE (tenant_id IS NULL OR tenant_id = current_tenant). Global policies read-only for tenants.';
COMMENT ON COLUMN "core.cedar_policies"."tenant_id" IS 'NULL = global policy';
CREATE INDEX "idx_cedar_policies_tenant_active"
ON "core.cedar_policies" ("tenant_id", "is_active");

CREATE TABLE IF NOT EXISTS "core.audit_logs" (
	-- SQL: BIGINT GENERATED ALWAYS AS IDENTITY (DrawDB exports BY DEFAULT)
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
	"created_at" TIMESTAMPTZ NOT NULL DEFAULT now(),
	PRIMARY KEY("seq")
);

COMMENT ON TABLE "core.audit_logs" IS 'RLS: ENABLE + FORCE (tenant_id). ygg_app has SELECT-only; inserts via SECURITY DEFINER audit_trigger_func().';
COMMENT ON COLUMN "core.audit_logs"."seq" IS 'SQL: BIGINT GENERATED ALWAYS AS IDENTITY (DrawDB exports BY DEFAULT)';
CREATE INDEX "idx_audit_logs_tenant_created"
ON "core.audit_logs" ("tenant_id", "created_at");

CREATE TABLE IF NOT EXISTS "core.outbox_events" (
	"id" UUID NOT NULL DEFAULT core.uuidv7(),
	"tenant_id" UUID NOT NULL,
	"topic" TEXT NOT NULL,
	"idempotency_key" TEXT NOT NULL,
	"payload" BYTEA NOT NULL,
	"trace_id" TEXT,
	"published_at" TIMESTAMPTZ,
	"created_at" TIMESTAMPTZ NOT NULL DEFAULT now(),
	PRIMARY KEY("id")
);

COMMENT ON TABLE "core.outbox_events" IS 'RLS: ENABLE + FORCE (tenant_id). Written inside same TxManager tx; published via LISTEN/NOTIFY + polling.';
CREATE UNIQUE INDEX "uq_outbox_tenant_idempotency"
ON "core.outbox_events" ("tenant_id", "idempotency_key");
CREATE INDEX "idx_outbox_unpublished"
ON "core.outbox_events" ("published_at", "created_at");

CREATE TABLE IF NOT EXISTS "core.sequences" (
	"id" UUID NOT NULL DEFAULT core.uuidv7(),
	"tenant_id" UUID NOT NULL,
	"org_unit_id" UUID,
	"scope_key" TEXT NOT NULL,
	"prefix" TEXT NOT NULL,
	"current_value" BIGINT NOT NULL DEFAULT 0,
	"pad_length" INT NOT NULL DEFAULT 6,
	PRIMARY KEY("id")
);

COMMENT ON TABLE "core.sequences" IS 'RLS: ENABLE + FORCE (tenant_id). Atomic counter via UPDATE ... SET current_value = current_value + 1 RETURNING.';
CREATE UNIQUE INDEX "uq_sequences_tenant_org_scope"
ON "core.sequences" ("tenant_id", "org_unit_id", "scope_key");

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

COMMENT ON TABLE "core.reference_registry" IS 'RLS: ENABLE + FORCE (tenant_id). Cross-module dependency registry to block hard delete when referenced.';
CREATE INDEX "idx_ref_registry_target"
ON "core.reference_registry" ("tenant_id", "target_entity", "target_id");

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
	"deleted_at" TIMESTAMPTZ,
	PRIMARY KEY("id")
);

COMMENT ON TABLE "core.files" IS 'RLS: ENABLE + FORCE (tenant_id). File metadata; binary stored via StorageDriver.';
CREATE UNIQUE INDEX "uq_files_tenant_object_key"
ON "core.files" ("tenant_id", "object_key");

CREATE TABLE IF NOT EXISTS "core.seeder_history" (
	"id" UUID NOT NULL DEFAULT core.uuidv7(),
	"seeder_name" TEXT NOT NULL,
	-- global or tenant:<uuid>
	"scope" TEXT NOT NULL,
	"checksum" TEXT NOT NULL,
	"applied_at" TIMESTAMPTZ NOT NULL DEFAULT now(),
	PRIMARY KEY("id")
);

COMMENT ON TABLE "core.seeder_history" IS 'NO RLS. Tracks version & checksum for idempotent seeders (app boot & per-tenant).';
COMMENT ON COLUMN "core.seeder_history"."scope" IS 'global or tenant:<uuid>';
CREATE UNIQUE INDEX "uq_seeder_history_name_scope"
ON "core.seeder_history" ("seeder_name", "scope");

CREATE TABLE IF NOT EXISTS "app_helpdesk.tickets" (
	"id" UUID NOT NULL DEFAULT core.uuidv7(),
	"tenant_id" UUID NOT NULL,
	"org_unit_id" UUID NOT NULL,
	-- Generated via SequenceService; SQL partial unique WHERE deleted_at IS NULL
	"ticket_no" TEXT NOT NULL,
	"title" TEXT NOT NULL,
	"description" TEXT,
	"status" TEXT NOT NULL DEFAULT 'open' CHECK(status IN ('open','in_progress','resolved','closed')),
	"priority" INT NOT NULL DEFAULT 3,
	-- int64 minor currency units
	"estimated_cost_minor" BIGINT NOT NULL DEFAULT 0,
	"requester_id" UUID NOT NULL,
	"assignee_id" UUID,
	"attachment_file_id" UUID,
	"version" BIGINT NOT NULL DEFAULT 1,
	"created_at" TIMESTAMPTZ NOT NULL DEFAULT now(),
	"updated_at" TIMESTAMPTZ NOT NULL DEFAULT now(),
	"deleted_at" TIMESTAMPTZ,
	PRIMARY KEY("id")
);

COMMENT ON TABLE "app_helpdesk.tickets" IS 'RLS: ENABLE + FORCE (tenant_id). No cross-module JOINs except core entities. Partial unique index needed in SQL: (tenant_id, ticket_no) WHERE deleted_at IS NULL.';
COMMENT ON COLUMN "app_helpdesk.tickets"."ticket_no" IS 'Generated via SequenceService; SQL partial unique WHERE deleted_at IS NULL';
COMMENT ON COLUMN "app_helpdesk.tickets"."estimated_cost_minor" IS 'int64 minor currency units';
CREATE UNIQUE INDEX "uq_tickets_tenant_no_active"
ON "app_helpdesk.tickets" ("tenant_id", "ticket_no");
CREATE INDEX "idx_tickets_tenant_status"
ON "app_helpdesk.tickets" ("tenant_id", "status");

CREATE TABLE IF NOT EXISTS "app_helpdesk.ticket_comments" (
	"id" UUID NOT NULL DEFAULT core.uuidv7(),
	"tenant_id" UUID NOT NULL,
	"ticket_id" UUID NOT NULL,
	"author_id" UUID NOT NULL,
	"body" TEXT NOT NULL,
	"version" BIGINT NOT NULL DEFAULT 1,
	"created_at" TIMESTAMPTZ NOT NULL DEFAULT now(),
	"updated_at" TIMESTAMPTZ NOT NULL DEFAULT now(),
	"deleted_at" TIMESTAMPTZ,
	PRIMARY KEY("id")
);

COMMENT ON TABLE "app_helpdesk.ticket_comments" IS 'RLS: ENABLE + FORCE (tenant_id).';
CREATE INDEX "idx_ticket_comments_ticket"
ON "app_helpdesk.ticket_comments" ("tenant_id", "ticket_id");
ALTER TABLE "core.tenant_memberships"
ADD FOREIGN KEY("tenant_id") REFERENCES "core.tenants"("id")
ON UPDATE NO ACTION ON DELETE RESTRICT;
ALTER TABLE "core.tenant_memberships"
ADD FOREIGN KEY("user_id") REFERENCES "core.users"("id")
ON UPDATE NO ACTION ON DELETE RESTRICT;
ALTER TABLE "core.tenant_memberships"
ADD FOREIGN KEY("default_org_unit_id") REFERENCES "core.org_units"("id")
ON UPDATE NO ACTION ON DELETE RESTRICT;
ALTER TABLE "core.org_units"
ADD FOREIGN KEY("tenant_id") REFERENCES "core.tenants"("id")
ON UPDATE NO ACTION ON DELETE RESTRICT;
ALTER TABLE "core.org_units"
ADD FOREIGN KEY("parent_id") REFERENCES "core.org_units"("id")
ON UPDATE NO ACTION ON DELETE RESTRICT;
ALTER TABLE "core.sessions"
ADD FOREIGN KEY("user_id") REFERENCES "core.users"("id")
ON UPDATE NO ACTION ON DELETE RESTRICT;
ALTER TABLE "core.sessions"
ADD FOREIGN KEY("active_tenant_id") REFERENCES "core.tenants"("id")
ON UPDATE NO ACTION ON DELETE RESTRICT;
ALTER TABLE "core.cedar_policies"
ADD FOREIGN KEY("tenant_id") REFERENCES "core.tenants"("id")
ON UPDATE NO ACTION ON DELETE RESTRICT;
ALTER TABLE "core.outbox_events"
ADD FOREIGN KEY("tenant_id") REFERENCES "core.tenants"("id")
ON UPDATE NO ACTION ON DELETE RESTRICT;
ALTER TABLE "core.sequences"
ADD FOREIGN KEY("tenant_id") REFERENCES "core.tenants"("id")
ON UPDATE NO ACTION ON DELETE RESTRICT;
ALTER TABLE "core.sequences"
ADD FOREIGN KEY("org_unit_id") REFERENCES "core.org_units"("id")
ON UPDATE NO ACTION ON DELETE RESTRICT;
ALTER TABLE "core.reference_registry"
ADD FOREIGN KEY("tenant_id") REFERENCES "core.tenants"("id")
ON UPDATE NO ACTION ON DELETE RESTRICT;
ALTER TABLE "core.files"
ADD FOREIGN KEY("tenant_id") REFERENCES "core.tenants"("id")
ON UPDATE NO ACTION ON DELETE RESTRICT;
ALTER TABLE "app_helpdesk.tickets"
ADD FOREIGN KEY("tenant_id") REFERENCES "core.tenants"("id")
ON UPDATE NO ACTION ON DELETE RESTRICT;
ALTER TABLE "app_helpdesk.tickets"
ADD FOREIGN KEY("org_unit_id") REFERENCES "core.org_units"("id")
ON UPDATE NO ACTION ON DELETE RESTRICT;
ALTER TABLE "app_helpdesk.tickets"
ADD FOREIGN KEY("requester_id") REFERENCES "core.users"("id")
ON UPDATE NO ACTION ON DELETE RESTRICT;
ALTER TABLE "app_helpdesk.tickets"
ADD FOREIGN KEY("assignee_id") REFERENCES "core.users"("id")
ON UPDATE NO ACTION ON DELETE RESTRICT;
ALTER TABLE "app_helpdesk.tickets"
ADD FOREIGN KEY("attachment_file_id") REFERENCES "core.files"("id")
ON UPDATE NO ACTION ON DELETE RESTRICT;
ALTER TABLE "app_helpdesk.ticket_comments"
ADD FOREIGN KEY("tenant_id") REFERENCES "core.tenants"("id")
ON UPDATE NO ACTION ON DELETE RESTRICT;
ALTER TABLE "app_helpdesk.ticket_comments"
ADD FOREIGN KEY("ticket_id") REFERENCES "app_helpdesk.tickets"("id")
ON UPDATE NO ACTION ON DELETE RESTRICT;
ALTER TABLE "app_helpdesk.ticket_comments"
ADD FOREIGN KEY("author_id") REFERENCES "core.users"("id")
ON UPDATE NO ACTION ON DELETE RESTRICT;
