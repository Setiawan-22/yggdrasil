CREATE SCHEMA IF NOT EXISTS core;
CREATE SCHEMA IF NOT EXISTS app_demo;

CREATE OR REPLACE FUNCTION core.uuidv7()
RETURNS UUID
LANGUAGE sql
VOLATILE
AS $$
  SELECT encode(
    set_byte(
      set_byte(
        b,
        6,
        (get_byte(b, 6) & 15) | 112
      ),
      8,
      (get_byte(b, 8) & 63) | 128
    ),
    'hex'
  )::uuid
  FROM (
    SELECT overlay(
      uuid_send(gen_random_uuid())
      placing substring(int8send(floor(extract(epoch FROM clock_timestamp()) * 1000)::bigint) FROM 3 FOR 6)
      from 1 for 6
    ) AS b
  ) s;
$$;

CREATE TABLE core.users (
  id UUID PRIMARY KEY DEFAULT core.uuidv7(),
  email TEXT NOT NULL UNIQUE,
  display_name TEXT NOT NULL,
  version BIGINT NOT NULL DEFAULT 1,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  deleted_at TIMESTAMPTZ
);

CREATE TABLE core.tenant_memberships (
  id UUID PRIMARY KEY DEFAULT core.uuidv7(),
  tenant_id UUID NOT NULL,
  user_id UUID NOT NULL REFERENCES core.users(id),
  role TEXT NOT NULL,
  version BIGINT NOT NULL DEFAULT 1,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  deleted_at TIMESTAMPTZ
);

CREATE INDEX idx_tenant_memberships_tenant ON core.tenant_memberships (tenant_id) WHERE deleted_at IS NULL;

CREATE TABLE core.audit_logs (
  id UUID PRIMARY KEY DEFAULT core.uuidv7(),
  seq BIGINT GENERATED ALWAYS AS IDENTITY NOT NULL,
  tenant_id UUID,
  user_id UUID,
  principal_type TEXT,
  trace_id TEXT,
  table_name TEXT NOT NULL,
  record_id UUID,
  operation TEXT NOT NULL,
  old_data JSONB,
  new_data JSONB,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX idx_audit_logs_tenant_created ON core.audit_logs (tenant_id, created_at DESC);
CREATE INDEX idx_audit_logs_trace_id ON core.audit_logs (trace_id);

CREATE TABLE app_demo.tickets (
  id UUID PRIMARY KEY DEFAULT core.uuidv7(),
  tenant_id UUID NOT NULL,
  title TEXT NOT NULL,
  status TEXT NOT NULL DEFAULT 'open',
  created_by UUID NOT NULL REFERENCES core.users(id),
  version BIGINT NOT NULL DEFAULT 1,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  deleted_at TIMESTAMPTZ
);

CREATE INDEX idx_tickets_tenant_active ON app_demo.tickets (tenant_id, created_at DESC) WHERE deleted_at IS NULL;
