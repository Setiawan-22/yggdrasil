---
name: yggdrasil-qc
description: Quality Control, architectural invariant, antislop, and security review checklist for Yggdrasil Engine PRs and milestones. Use whenever reviewing, auditing, or verifying Go, PostgreSQL/sqlc, Protobuf/ConnectRPC, or Svelte 5 code in this repository.
---

# yggdrasil-qc

Perform strict, evidence-based Quality Control on Yggdrasil Engine changes before merging or marking a milestone complete.

## 1. Required Baseline
Read before reviewing:
- `docs/rules/ENGINEERING_RULES.md`
- `docs/blueprint/ERROR_CONTRACT.md`
- `docs/blueprint/ERD_V0_1.md` (when migrations or queries are touched)

Also apply `.agents/skills/antislop/SKILL.md` and `.agents/skills/security-audit/SKILL.md` (Guidance mode) for code quality and security checks.

## 2. Automated Verification Gates (Run Real Commands)
Run only the gates relevant to the changed areas, and report exact pass/fail output:
- **Go:** `go vet ./...` and `go test -race -count=1 ./...` (on Linux or via `golang:1.27` Docker container if host lacks CGO).
- **SQL / Schema:** `sqlc diff` (zero drift between SQL migrations, queries, and generated Go).
- **Protobuf:** `buf lint`, `buf format -d --exit-code`, and `buf breaking --against '.git#branch=main'` (additive-only).
- **Frontend (`ui/`):** `pnpm check` (`0` errors/warnings) and `pnpm build`.

## 3. Yggdrasil Invariant Checklist
Mark each applicable item **PASS**, **FAIL**, or **N/A** with `file:line` evidence:

### Database, `TxManager` & Multi-Tenancy
- [ ] Zero business queries use `*pgxpool.Pool` directly; all go through `TxManager` (`DBTX` / `pgx.Tx`).
- [ ] `TxManager` sets `app.tenant_id`, `app.user_id`, `app.trace_id` (`1..64` safe ASCII), and `app.principal_type` with `set_config(..., true)` (`is_local = true`).
- [ ] Business tables have `id UUIDv7`, `tenant_id`, `version`, `created_at`, `updated_at`, `deleted_at`, `ENABLE` + `FORCE ROW LEVEL SECURITY` using `NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid`, and composite tenant-safe FKs `(tenant_id, id)` where referencing tenant-scoped parents.
- [ ] `core.users` remains outside RLS and `password_hash` / secrets are redacted from `core.audit_logs`.
- [ ] Schema migrations follow expand/contract (no destructive `DROP`/`RENAME` breaking active binaries).

### Go, IAM/Cedar & Error Contract
- [ ] Business mutation + `outbox_events` + `river_jobs` occur inside the same `TxManager` transaction.
- [ ] Every ConnectRPC handler enforces Cedar authorization explicitly and derives identity from verified session/JWT (never trusting raw `X-Tenant-Id` / `X-User-Id` headers).
- [ ] Errors use `kernel/errcontract` (`code`, `i18n_key`, `params`, `field_errors[]`, `trace_id`, `retryable`), reassign `cErr = cErr.WithDetail(...)`, and never leak raw SQL/stack traces.
- [ ] Structured `slog` JSON logs include `trace_id`, `tenant_id`, `user_id` and zero secrets/PII.

### Frontend (`ui/`, Svelte 5)
- [ ] Pure Svelte 5 Runes (`$state`, `$derived`, `$effect`, `$props`); zero Svelte 4 syntax (`export let`, `$:`, `createEventDispatcher`) and zero `<svelte:component>`.
- [ ] Zero raw `fetch()` to business endpoints (ConnectRPC generated client only) and zero hardcoded hex/rgb colors (`--ygg-*` tokens only).
- [ ] `DynamicForm` renders `FieldErrorInfo[]` arrays per field; `DynamicGrid` uses `@tanstack/table-core` + `@tanstack/virtual-core` with Cedar-filtered `ContextMenu`.

### Antislop & Scope
- [ ] Zero single-implementation interfaces (except official driver interfaces: Storage, Notifier, Search, Cache, Report), zero dead code, zero speculative "for later" code, and comments explain *why* not *what*.

## 4. Output Format
Return:
1. **Verdict:** `PASS` or `FAIL`
2. **Checks Run:** exact commands and outcomes
3. **Blocking Findings (`[B-N]`):** `file:line`, violated rule, and exact fix required
4. **Non-Blocking Notes (`[NB-N]`):** optional improvements for follow-up
