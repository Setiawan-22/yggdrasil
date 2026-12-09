# Yggdrasil Engine — ERD Ekstensi Kernel v0.4 (Hardening & Release Candidate)

Dokumen ini mendefinisikan ekstensi skema PostgreSQL 17 untuk **v0.4**, melanjutkan [ERD_V0_3.md](ERD_V0_3.md) dengan mematuhi `docs/rules/ENGINEERING_RULES.md`:
- **Expand/Contract Only (`K3`):** Hanya menambah tabel dan kolom baru; tidak ada `DROP` atau `RENAME` destruktif.
- **Standar Tenant-Scoped:** `id UUIDv7` (`core.uuidv7()`), `ENABLE + FORCE ROW LEVEL SECURITY` dengan `NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid`, `version BIGINT`, `created_at`, `updated_at`, `deleted_at`, composite FK `(tenant_id, id)`, dan index eksplisit di semua kolom FK.
- **Redaksi Secret:** `core.audit_trigger_func()` memperluas daftar redaksi untuk `wrapped_dek_ciphertext` dan `auth_secret_ciphertext`.

---

## 1. Diagram Relasi Entitas Tambahan v0.4 (`core.*`)

```mermaid
erDiagram
  "core.pii_key_rings" {
    uuid id PK "UUIDv7"
    uuid tenant_id FK "unique (tenant_id, subject_type, subject_id) WHERE deleted_at IS NULL"
    text subject_type "user|ticket_requester|customer|custom"
    uuid subject_id
    int key_version "master key version"
    bytea wrapped_dek_ciphertext "REDACTED in audit"
    timestamptz shredded_at "nullable"
    bigint version
    timestamptz created_at
    timestamptz updated_at
    timestamptz deleted_at
  }
  "core.data_retention_policies" {
    uuid id PK "UUIDv7"
    uuid tenant_id FK "unique (tenant_id, entity_type) WHERE deleted_at IS NULL"
    text entity_type
    int retention_days
    text action "anonymize|soft_delete|purge|crypto_shred"
    boolean is_active
    bigint version
    timestamptz created_at
    timestamptz updated_at
    timestamptz deleted_at
  }
  "core.erasure_requests" {
    uuid id PK "UUIDv7"
    uuid tenant_id FK
    text subject_type
    uuid subject_id
    text reason
    text status "pending|approved|processing|completed|rejected"
    uuid requested_by FK "nullable"
    uuid approved_by FK "nullable"
    timestamptz completed_at "nullable"
    text error_message "nullable"
    bigint version
    timestamptz created_at
    timestamptz updated_at
    timestamptz deleted_at
  }
  "core.backup_schedules" {
    uuid id PK "UUIDv7"
    text name "unique WHERE deleted_at IS NULL"
    text cron_expr
    int retention_count
    text storage_prefix
    boolean include_globals
    boolean is_active
    bigint version
    timestamptz created_at
    timestamptz updated_at
    uuid created_by "nullable"
    uuid updated_by "nullable"
    timestamptz deleted_at
  }
  "core.backup_runs" {
    uuid id PK "UUIDv7"
    uuid schedule_id FK "nullable -> core.backup_schedules(id)"
    text trigger_kind "manual|scheduled"
    text status "queued|running|completed|failed"
    text object_key
    bigint size_bytes
    text sha256_checksum
    text pg_version
    timestamptz started_at "nullable"
    timestamptz finished_at "nullable"
    text error_message "nullable"
    bigint version
    timestamptz created_at
    timestamptz updated_at
    uuid triggered_by "nullable"
  }
  "core.external_modules" {
    uuid id PK "UUIDv7"
    text module_key "unique WHERE deleted_at IS NULL"
    text display_name
    text endpoint_url
    text[] capabilities
    bytea auth_secret_ciphertext "nullable, REDACTED in audit"
    text status "active|disabled|unhealthy"
    timestamptz last_health_at "nullable"
    text last_health_error "nullable"
    bigint version
    timestamptz created_at
    timestamptz updated_at
    timestamptz deleted_at
  }

  "core.backup_schedules" ||--o{ "core.backup_runs" : "triggers"
```

---

## 2. Catatan Skema & Migrasi

### `migrations/core/010_v0_4_privacy_pdp.sql`
- **`core.pii_key_rings`:**
  - Tenant-scoped (`ENABLE + FORCE ROW LEVEL SECURITY`).
  - Unique partial index `(tenant_id, subject_type, subject_id) WHERE deleted_at IS NULL`.
  - Setelah `CryptoShredSubject`, kolom `wrapped_dek_ciphertext` dikosongkan (`'\x'::bytea`) dan `shredded_at` diisi timestamp UTC agar PII subjek tidak bisa didekripsi kembali.
- **`core.data_retention_policies`:**
  - Tenant-scoped (`ENABLE + FORCE ROW LEVEL SECURITY`), check constraint `retention_days >= 1` dan `action IN ('anonymize','soft_delete','purge','crypto_shred')`.
- **`core.erasure_requests`:**
  - Tenant-scoped (`ENABLE + FORCE ROW LEVEL SECURITY`), index `(tenant_id, status, created_at DESC)`, serta audit trigger pada ketiga tabel.

### `migrations/core/011_v0_4_backup_and_modules.sql`
- **`core.backup_schedules` & `core.backup_runs`:**
  - Bersifat **platform/system-level** (backup mencakup seluruh cluster PostgreSQL termasuk lintas tenant), hanya diakses via `WithinSystemTx` oleh `super_admin` (`core.admin.backup.manage`) atau `System`.
  - Index eksplisit pada `core.backup_runs(schedule_id)` dan `core.backup_runs(status, created_at DESC)`.
- **`core.external_modules`:**
  - Bersifat **platform/system-level** (`K10` out-of-process gRPC module registry), diakses via `WithinSystemTx` dengan izin `core.admin.module.manage`.
  - `core.audit_trigger_func()` diperbarui (secara additive) agar `wrapped_dek_ciphertext` dan `auth_secret_ciphertext` selalu diganti `'[REDACTED]'` sebelum masuk ke `core.audit_logs`.
