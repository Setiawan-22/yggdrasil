-- 001_roles_and_extensions.sql
-- Least-privilege database roles, public schema hardening, ltree extension,
-- and core utility functions (UUIDv7 + version/updated_at trigger).

DO $$
BEGIN
  IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'ygg_app') THEN
    CREATE ROLE ygg_app WITH
      LOGIN
      NOSUPERUSER
      NOCREATEDB
      NOCREATEROLE
      NOINHERIT
      NOREPLICATION
      NOBYPASSRLS
      PASSWORD 'ygg_app_dev_password';
  END IF;

  IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'ygg_audit_writer') THEN
    CREATE ROLE ygg_audit_writer WITH
      NOLOGIN
      NOSUPERUSER
      NOCREATEDB
      NOCREATEROLE
      NOINHERIT
      NOREPLICATION
      BYPASSRLS;
  END IF;
END
$$;

REVOKE ALL ON SCHEMA public FROM PUBLIC;
DO $$
BEGIN
  EXECUTE format('REVOKE TEMP ON DATABASE %I FROM PUBLIC, ygg_app', current_database());
END
$$;

CREATE EXTENSION IF NOT EXISTS ltree WITH SCHEMA public;
GRANT USAGE ON SCHEMA public TO ygg_app, ygg_audit_writer;

CREATE SCHEMA IF NOT EXISTS core;

-- PG17 lacks built-in uuidv7(); pin search_path to pg_catalog per NBH-07.
CREATE OR REPLACE FUNCTION core.uuidv7()
RETURNS UUID
LANGUAGE sql
VOLATILE
SET search_path = pg_catalog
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

-- Automatically sets updated_at and increments version unless the UPDATE statement
-- already incremented version explicitly for optimistic locking.
CREATE OR REPLACE FUNCTION core.touch_version_and_updated_at()
RETURNS TRIGGER
LANGUAGE plpgsql
SET search_path = pg_catalog
AS $$
BEGIN
  NEW.updated_at := clock_timestamp();
  IF NEW.version = OLD.version THEN
    NEW.version := OLD.version + 1;
  END IF;
  RETURN NEW;
END;
$$;
