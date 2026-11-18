# Spike 2 — `TxManager` + PostgreSQL 17 RLS + `sqlc` + Audit Trigger

Prototype validating Yggdrasil Engine's multi-tenant database isolation, `TxManager` session-GUC lifecycle, `sqlc` (`pgx/v5`) `DBTX` boundary, and automatic database-level audit logging.

## 1. Architecture & Schema Design

### Roles & Least-Privilege Separation (`migrations/001_roles.sql`, `migrations/003_rls_audit.sql`)
- **`ygg_owner`**: Migration/table owner role (`POSTGRES_USER` in `docker-compose.yml`). Owns schemas `core`, `app_demo`, all tables, `core.uuidv7()`, and `core.audit_trigger_func()`.
- **`ygg_app`**: Application runtime role (`LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT NOREPLICATION NOBYPASSRLS`). Used exclusively by `pgxpool` in Go.
  - `TEMP` privilege on `ygg_spike02` is revoked from `PUBLIC` and `ygg_app` to eliminate `pg_temp` function-shadowing surface.
  - Granted `USAGE` on `core` and `app_demo`.
  - Granted `SELECT, INSERT, UPDATE, DELETE` on `core.users`, `core.tenant_memberships`, and `app_demo.tickets`.
  - Granted **`SELECT` ONLY** on `core.audit_logs` (direct `INSERT`, `UPDATE`, `DELETE`, `TRUNCATE` fail with `SQLSTATE 42501`), governed by RLS (`audit_logs_read_isolation`).

### Tables & PostgreSQL 17 `UUIDv7` (`migrations/002_schema.sql`)
Because PostgreSQL 17 has no built-in `uuidv7()`, `core.uuidv7()` implements RFC 9562 Section 5.7 in pure SQL using `clock_timestamp()`, `int8send()`, `gen_random_uuid()`, and `set_byte()`, set as `DEFAULT core.uuidv7()` on every primary key (essential for trigger-generated `core.audit_logs.id` rows). Application code supplies `uuid.NewV7()` (`github.com/google/uuid`) for entity inserts.

| Table | RLS | Key Columns & Constraints |
|---|---|---|
| `core.users` | Disabled (global identity) | `id UUIDv7 PK`, `email UNIQUE`, `display_name`, `version BIGINT DEFAULT 1`, `created_at`/`updated_at`/`deleted_at TIMESTAMPTZ` |
| `core.tenant_memberships` | `ENABLE` + `FORCE ROW LEVEL SECURITY` | `id UUIDv7 PK`, `tenant_id UUID NOT NULL`, `user_id -> core.users(id)`, `role`, `version`, `created_at`/`updated_at`/`deleted_at` |
| `app_demo.tickets` | `ENABLE` + `FORCE ROW LEVEL SECURITY` | `id UUIDv7 PK`, `tenant_id UUID NOT NULL`, `title`, `status`, `created_by -> core.users(id)`, `version`, `created_at`/`updated_at`/`deleted_at` |
| `core.audit_logs` | `ENABLE` + `FORCE ROW LEVEL SECURITY` (`SELECT`-only to `ygg_app`) | `id UUIDv7 PK`, `seq BIGINT GENERATED ALWAYS AS IDENTITY`, `tenant_id`, `user_id`, `principal_type`, `trace_id`, `table_name`, `record_id`, `operation`, `old_data JSONB`, `new_data JSONB`, `created_at TIMESTAMPTZ` |

### Fail-Closed RLS & Audit Trigger (`migrations/003_rls_audit.sql`)
- Policy on `core.tenant_memberships` and `app_demo.tickets`:
  ```sql
  USING (tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid)
  WITH CHECK (tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid)
  ```
  - `NULLIF(..., '')` ensures unset (`NULL`) or empty (`''`, e.g., `WithinSystemTx`) yields `NULL::uuid` instead of throwing `22P02`, causing `SELECT`/`UPDATE`/`DELETE` to return 0 rows and `INSERT` to fail with `SQLSTATE 42501`.
  - Soft-delete filtering (`deleted_at IS NULL`) is enforced in `sqlc` queries rather than RLS `USING` so `UPDATE ... SET deleted_at = now()` passes `WITH CHECK`.
- Policy on `core.audit_logs`:
  ```sql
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
  ```
  - Tenant-scoped `WithinTx(TenantA)` queries can read only Tenant A's audit logs (`WithinTx(TenantA)` reading Tenant B's `record_id` or `trace_id` returns 0 rows), unset-GUC raw `ygg_app` queries return 0 rows, and `WithinSystemTx` (`app.tenant_id = ''`, `app.principal_type = 'System'`) can read audit logs for system verification.
- `core.audit_trigger_func()` is `SECURITY DEFINER SET search_path = core, pg_catalog` owned by `ygg_owner`, attached `AFTER INSERT OR UPDATE OR DELETE` on `app_demo.tickets` and `core.tenant_memberships`. It derives `tenant_id` from the mutated row first (`OLD`/`NEW`) and falls back to `app.tenant_id` so even `ygg_owner` maintenance DML attributes the row's true tenant.

## 2. `TxManager` + `sqlc` Pattern

- **`txmanager/txmanager.go`**:
  - `TxManager` holds an unexported `pool *pgxpool.Pool` with **no `Pool()` getter**, structurally preventing business queries from bypassing transaction-scoped GUCs.
  - `WithinTx(ctx, tc, fn)` rejects `nil ctx`, `nil fn`, `TenantID == uuid.Nil`, `UserID == uuid.Nil`, blank/whitespace/NUL-byte `TraceID`, and invalid `PrincipalType` (`User`, `ServiceAccount`, `System`) before acquiring a DB connection, begins a transaction, defers a panic/cancel-safe rollback using `context.WithoutCancel(ctx)` (logging rollback errors with `rbCtx` and `"error", rbErr`), executes a single round-trip:
    ```sql
    SELECT
      set_config('app.tenant_id', $1, true),
      set_config('app.user_id', $2, true),
      set_config('app.trace_id', $3, true),
      set_config('app.principal_type', $4, true)
    ```
    (`is_local = true`), runs `fn(tx)`, and commits.
  - `WithinSystemTx(ctx, traceID, userID, fn)` sets `app.tenant_id = ''` and `app.principal_type = 'System'` for non-RLS `core.users` and `core.audit_logs` queries while RLS tables still fail closed.
- **`sqlc.yaml` & `db/`**:
  - Uses `sql_package: "pgx/v5"` and `emit_interface: false` (Antislop: no single-implementation wrapper interface).
  - Callers instantiate `db.New(tx)` inside `TxManager` callbacks using `pgx.Tx` (`db.DBTX`).

## 3. Reproducing Locally

```powershell
# 1. Regenerate sqlc bindings (if queries/schema change)
$env:PATH = "C:\Program Files\Go\bin;C:\Users\rahmat\go\bin;" + $env:PATH
cd "d:\Project app\Yggdrasil\spikes\02-rls-audit"
sqlc generate

# 2. Start PostgreSQL 17 container and wait for healthy status
docker compose up -d --wait

# 3. Static check and integration tests (Windows host without gcc)
go vet ./...
go test -v -count=1 ./...

# 4. Race-detector run via ephemeral Linux Go container (when gcc is absent on Windows)
docker run --rm --network 02-rls-audit_default `
  -v "d:\Project app\Yggdrasil\spikes\02-rls-audit:/src" -w /src `
  -e SPIKE02_APP_DSN="postgres://ygg_app:ygg_app_dev_password@ygg-spike02-postgres:5432/ygg_spike02?sslmode=disable" `
  golang:1.26-bookworm go test -v -race -count=1 ./...
```

To reset the database volume cleanly after schema edits:
```powershell
docker compose down -v
docker compose up -d --wait
```

## 4. Observed Verification Results

### Native Windows (`go test -v -count=1 ./...`)
```text
=== RUN   TestRoleAndRLSCatalog
--- PASS: TestRoleAndRLSCatalog (0.03s)
=== RUN   TestUnsetAndEmptyTenantIDFailClosed
--- PASS: TestUnsetAndEmptyTenantIDFailClosed (0.04s)
=== RUN   TestCrossTenantSpoofRejection
--- PASS: TestCrossTenantSpoofRejection (0.05s)
=== RUN   TestConcurrent100GoroutinesIsolationAndAudit
--- PASS: TestConcurrent100GoroutinesIsolationAndAudit (0.36s)
=== RUN   TestGUCHygieneAcrossCommitRollbackAndPanic
--- PASS: TestGUCHygieneAcrossCommitRollbackAndPanic (0.04s)
=== RUN   TestAuditTamperResistanceOptimisticLockAndUUIDv7
--- PASS: TestAuditTamperResistanceOptimisticLockAndUUIDv7 (0.05s)
=== RUN   TestAuditLogsRLSIsolation
--- PASS: TestAuditLogsRLSIsolation (0.06s)
=== RUN   TestTxManagerInputValidation
--- PASS: TestTxManagerInputValidation (0.01s)
PASS
ok  	yggdrasil/spikes/02-rls-audit	0.773s
```

### Linux Race Detector (`golang:1.26-bookworm`, `go test -v -race -count=1 ./...`)
```text
=== RUN   TestRoleAndRLSCatalog
--- PASS: TestRoleAndRLSCatalog (0.04s)
=== RUN   TestUnsetAndEmptyTenantIDFailClosed
--- PASS: TestUnsetAndEmptyTenantIDFailClosed (0.06s)
=== RUN   TestCrossTenantSpoofRejection
--- PASS: TestCrossTenantSpoofRejection (0.06s)
=== RUN   TestConcurrent100GoroutinesIsolationAndAudit
--- PASS: TestConcurrent100GoroutinesIsolationAndAudit (0.32s)
=== RUN   TestGUCHygieneAcrossCommitRollbackAndPanic
--- PASS: TestGUCHygieneAcrossCommitRollbackAndPanic (0.04s)
=== RUN   TestAuditTamperResistanceOptimisticLockAndUUIDv7
--- PASS: TestAuditTamperResistanceOptimisticLockAndUUIDv7 (0.04s)
=== RUN   TestAuditLogsRLSIsolation
--- PASS: TestAuditLogsRLSIsolation (0.07s)
=== RUN   TestTxManagerInputValidation
--- PASS: TestTxManagerInputValidation (0.02s)
PASS
ok  	yggdrasil/spikes/02-rls-audit	1.664s
```

### Key Findings for v0.1
1. **Intra-transaction audit log ordering (`seq` identity column)**: Multiple mutations within one PostgreSQL transaction share `transaction_timestamp()` (`now()`) and can share the same millisecond in `core.uuidv7()` (whose lower bits are random). Adding `seq BIGINT GENERATED ALWAYS AS IDENTITY` on `core.audit_logs` guarantees deterministic audit replay ordering (`ORDER BY seq ASC`).
2. **Aborted transaction semantics on RLS write rejection**: When an `INSERT`/`UPDATE` violates an RLS `WITH CHECK` (`SQLSTATE 42501`) inside a transaction, PostgreSQL enters aborted state (`25P02`), so callers must roll back (do not attempt `Commit` after ignoring a statement error).
3. **`is_local = true` pool hygiene**: With `MaxConns = 1`, `Commit`, error `Rollback`, and `panic` `Rollback` all returned the identical `pg_backend_pid()` to the pool with `NULL` session GUCs and 0 leaked rows.
