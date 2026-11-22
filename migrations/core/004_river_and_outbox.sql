-- 004_river_and_outbox.sql
-- River v0.51.2 queue schema inside core.* (ERD_V0_1.md #5) + System dispatch RLS policies for core.outbox_events.

CREATE TABLE IF NOT EXISTS core.river_migration (
  line TEXT NOT NULL,
  version BIGINT NOT NULL,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  CONSTRAINT line_length CHECK (char_length(line) > 0 AND char_length(line) < 128),
  CONSTRAINT version_gte_1 CHECK (version >= 1),
  PRIMARY KEY (line, version)
);

INSERT INTO core.river_migration (line, version)
VALUES
  ('main', 1),
  ('main', 2),
  ('main', 3),
  ('main', 4),
  ('main', 5),
  ('main', 6),
  ('main', 7),
  ('main', 8)
ON CONFLICT (line, version) DO NOTHING;

CREATE TYPE core.river_job_state AS ENUM (
  'available',
  'cancelled',
  'completed',
  'discarded',
  'pending',
  'retryable',
  'running',
  'scheduled'
);

CREATE FUNCTION core.river_job_state_in_bitmask(bitmask BIT(8), state core.river_job_state)
RETURNS BOOLEAN
LANGUAGE SQL
IMMUTABLE
SET search_path = core, pg_catalog
AS $$
  SELECT CASE state
    WHEN 'available' THEN get_bit(bitmask, 7)
    WHEN 'cancelled' THEN get_bit(bitmask, 6)
    WHEN 'completed' THEN get_bit(bitmask, 5)
    WHEN 'discarded' THEN get_bit(bitmask, 4)
    WHEN 'pending'   THEN get_bit(bitmask, 3)
    WHEN 'retryable' THEN get_bit(bitmask, 2)
    WHEN 'running'   THEN get_bit(bitmask, 1)
    WHEN 'scheduled' THEN get_bit(bitmask, 0)
    ELSE 0
  END = 1;
$$;

CREATE TABLE core.river_job (
  id BIGSERIAL PRIMARY KEY,
  state core.river_job_state NOT NULL DEFAULT 'available',
  attempt SMALLINT NOT NULL DEFAULT 0,
  max_attempts SMALLINT NOT NULL DEFAULT 25,
  attempted_at TIMESTAMPTZ,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  finalized_at TIMESTAMPTZ,
  scheduled_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  priority SMALLINT NOT NULL DEFAULT 1,
  args JSONB NOT NULL,
  attempted_by TEXT[],
  errors JSONB[],
  kind TEXT NOT NULL,
  metadata JSONB NOT NULL DEFAULT '{}'::jsonb,
  queue TEXT NOT NULL DEFAULT 'default',
  tags VARCHAR(255)[] NOT NULL DEFAULT '{}',
  unique_key BYTEA,
  unique_states BIT(8),
  CONSTRAINT finalized_or_finalized_at_null CHECK (
    (finalized_at IS NULL AND state NOT IN ('cancelled', 'completed', 'discarded')) OR
    (finalized_at IS NOT NULL AND state IN ('cancelled', 'completed', 'discarded'))
  ),
  CONSTRAINT max_attempts_is_positive CHECK (max_attempts > 0),
  CONSTRAINT priority_in_range CHECK (priority >= 1 AND priority <= 4),
  CONSTRAINT queue_length CHECK (char_length(queue) > 0 AND char_length(queue) < 128),
  CONSTRAINT kind_length CHECK (char_length(kind) > 0 AND char_length(kind) < 128)
);

CREATE INDEX river_job_kind
  ON core.river_job USING btree (kind);
CREATE INDEX river_job_state_and_finalized_at_index
  ON core.river_job USING btree (state, finalized_at) WHERE finalized_at IS NOT NULL;
CREATE INDEX river_job_prioritized_fetching_index
  ON core.river_job USING btree (state, queue, priority, scheduled_at, id);
CREATE INDEX river_job_args_index
  ON core.river_job USING gin (args);
CREATE INDEX river_job_metadata_index
  ON core.river_job USING gin (metadata);
CREATE UNIQUE INDEX river_job_unique_idx
  ON core.river_job (unique_key)
  WHERE unique_key IS NOT NULL
    AND unique_states IS NOT NULL
    AND core.river_job_state_in_bitmask(unique_states, state);

CREATE UNLOGGED TABLE core.river_leader (
  elected_at TIMESTAMPTZ NOT NULL,
  expires_at TIMESTAMPTZ NOT NULL,
  leader_id TEXT NOT NULL,
  name TEXT PRIMARY KEY DEFAULT 'default',
  CONSTRAINT name_length CHECK (name = 'default'),
  CONSTRAINT leader_id_length CHECK (char_length(leader_id) > 0 AND char_length(leader_id) < 128)
);

CREATE TABLE core.river_queue (
  name TEXT PRIMARY KEY NOT NULL,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  metadata JSONB NOT NULL DEFAULT '{}'::jsonb,
  paused_at TIMESTAMPTZ,
  updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE core.river_notification (
  id BIGSERIAL PRIMARY KEY,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  payload TEXT NOT NULL,
  topic TEXT NOT NULL,
  CONSTRAINT topic_length CHECK (length(topic) > 0 AND length(topic) < 128)
);

CREATE INDEX river_notification_created_at_idx
  ON core.river_notification (created_at);
CREATE INDEX river_notification_topic_id_idx
  ON core.river_notification (topic, id);

GRANT SELECT, INSERT, UPDATE, DELETE ON
  core.river_migration,
  core.river_job,
  core.river_leader,
  core.river_queue,
  core.river_notification
TO ygg_app;

GRANT USAGE, SELECT, UPDATE ON ALL SEQUENCES IN SCHEMA core TO ygg_app;
GRANT EXECUTE ON FUNCTION core.river_job_state_in_bitmask(BIT(8), core.river_job_state) TO ygg_app;

-- Allow System-scoped Outbox Dispatcher (empty app.tenant_id) to claim, update, and purge
-- published outbox events while keeping tenant-scoped queries strictly isolated and unset GUCs fail-closed.
CREATE POLICY outbox_system_dispatch_select ON core.outbox_events
  FOR SELECT
  TO ygg_app
  USING (
    pg_catalog.current_setting('app.principal_type', true) = 'System'
    AND NULLIF(pg_catalog.current_setting('app.tenant_id', true), '') IS NULL
  );

CREATE POLICY outbox_system_dispatch_update ON core.outbox_events
  FOR UPDATE
  TO ygg_app
  USING (
    pg_catalog.current_setting('app.principal_type', true) = 'System'
    AND NULLIF(pg_catalog.current_setting('app.tenant_id', true), '') IS NULL
  )
  WITH CHECK (
    pg_catalog.current_setting('app.principal_type', true) = 'System'
    AND NULLIF(pg_catalog.current_setting('app.tenant_id', true), '') IS NULL
  );

CREATE POLICY outbox_system_purge_delete ON core.outbox_events
  FOR DELETE
  TO ygg_app
  USING (
    status = 'published'
    AND pg_catalog.current_setting('app.principal_type', true) = 'System'
    AND NULLIF(pg_catalog.current_setting('app.tenant_id', true), '') IS NULL
  );
