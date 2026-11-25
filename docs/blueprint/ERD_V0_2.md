# Yggdrasil Engine — ERD Ekstensi Kernel v0.2 (Operasional & Kolaborasi)

Dokumen ini mendefinisikan ekstensi skema PostgreSQL 17 untuk **v0.2-alpha / v0.2-beta**, melanjutkan fondasi [ERD_V0_1.md](ERD_V0_1.md) dengan mematuhi seluruh invariant `docs/rules/ENGINEERING_RULES.md`:
- **Expand/Contract Only (`K3`):** Seluruh perubahan pada tabel v0.1 (`core.sessions`, `core.audit_logs`) murni *additive* (kolom baru `NULL` atau memiliki default aman; nol `DROP`/`RENAME`).
- **Standar Tabel Tenant-Scoped:** Semua tabel ber-`tenant_id` wajib menggunakan `id UUIDv7` (`core.uuidv7()`), `ENABLE` + `FORCE ROW LEVEL SECURITY` dengan ekspresi `NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid`, `version BIGINT`, `created_at`, `updated_at`, `deleted_at`, composite FK tenant-safe `(tenant_id, id)` jika merujuk parent tenant-scoped, dan index eksplisit pada setiap kolom FK.
- **Zero Extra ERD untuk Modul Aplikasi:** Skema `app_helpdesk` **tidak memerlukan tabel baru** untuk workflow, approval, maupun notifikasi — semuanya ditangani secara generik oleh tabel Kernel `core.*`.
- **Redaksi Secret di Audit Log:** Fungsi audit trigger memperluas daftar redaksi kolom sensitif (`password_hash`, `ciphertext`, `encrypted_dek`, `nonce`, `dek_nonce`) agar material kriptografi Vault tidak pernah tercatat di `core.audit_logs`.

---

## 1. Diagram Relasi Entitas Tambahan v0.2 (`core.*`)

```mermaid
erDiagram
  "core.dynamic_configs" {
    uuid id PK "UUIDv7"
    uuid tenant_id FK "nullable = global default"
    uuid org_unit_id FK "nullable = tenant-wide"
    text config_key "unique NULLS NOT DISTINCT (tenant_id, org_unit_id, config_key)"
    text value_type "bool|int|string|json"
    jsonb value_json
    boolean is_feature_flag
    text description "nullable"
    bigint version
    timestamptz created_at
    timestamptz updated_at
    uuid created_by "nullable"
    uuid updated_by "nullable"
    timestamptz deleted_at
  }
  "core.vault_secrets" {
    uuid id PK "UUIDv7"
    uuid tenant_id FK
    text secret_key "unique (tenant_id, secret_key) WHERE deleted_at IS NULL"
    bytea ciphertext "REDACTED in audit_logs"
    bytea nonce "REDACTED in audit_logs"
    bytea encrypted_dek "REDACTED in audit_logs"
    bytea dek_nonce "REDACTED in audit_logs"
    int kek_version "referensi versi YGG_VAULT_MASTER_KEY"
    text description "nullable"
    bigint version
    timestamptz created_at
    timestamptz updated_at
    uuid created_by "nullable"
    uuid updated_by "nullable"
    timestamptz deleted_at
  }
  "core.workflow_definitions" {
    uuid id PK "UUIDv7"
    uuid tenant_id FK "nullable = global code-seeded"
    text workflow_key "e.g. helpdesk.ticket"
    text entity_type "e.g. helpdesk.ticket"
    int def_version
    jsonb graph_json "states, transitions, guards, labels (visual read-only)"
    text checksum
    boolean is_active
    timestamptz created_at
    timestamptz updated_at
  }
  "core.approval_policies" {
    uuid id PK "UUIDv7"
    uuid tenant_id FK
    uuid org_unit_id FK "nullable = semua cabang"
    text workflow_key
    text transition_key "e.g. submit_for_approval"
    text name
    jsonb condition_json "mis. priority==URGENT atau estimated_cost_minor>=threshold"
    jsonb steps_json "array jenjang: [{order, role_code, min_approvals}]"
    boolean is_active
    bigint version
    timestamptz created_at
    timestamptz updated_at
    uuid created_by "nullable"
    uuid updated_by "nullable"
    timestamptz deleted_at
  }
  "core.workflow_instances" {
    uuid id PK "UUIDv7"
    uuid tenant_id FK
    uuid org_unit_id FK "nullable"
    text workflow_key
    int def_version
    text entity_type
    uuid entity_id "unique (tenant_id, entity_type, entity_id) WHERE deleted_at IS NULL"
    text current_state
    text status "active|pending_approval|completed|cancelled"
    int current_step_order "0 jika tidak sedang approval"
    bigint version
    timestamptz created_at
    timestamptz updated_at
    uuid created_by "nullable"
    uuid updated_by "nullable"
    timestamptz deleted_at
  }
  "core.approval_tasks" {
    uuid id PK "UUIDv7"
    uuid tenant_id FK
    uuid instance_id FK "composite FK (tenant_id, instance_id)"
    uuid policy_id FK "composite FK (tenant_id, policy_id)"
    int step_order
    text required_role
    uuid assignee_membership_id FK "nullable, core.tenant_memberships"
    text decision "pending|approved|rejected|skipped"
    uuid decided_by_membership_id FK "nullable, core.tenant_memberships"
    text comment "nullable"
    timestamptz decided_at "nullable"
    bigint version
    timestamptz created_at
    timestamptz updated_at
    timestamptz deleted_at
  }
  "core.notification_templates" {
    uuid id PK "UUIDv7"
    uuid tenant_id FK "nullable = global template"
    text template_key
    text channel "email|in_app|webhook"
    text locale "e.g. id-ID|en-US"
    text subject_tpl
    text body_tpl
    boolean is_active
    bigint version
    timestamptz created_at
    timestamptz updated_at
    uuid created_by "nullable"
    uuid updated_by "nullable"
    timestamptz deleted_at
  }
  "core.notifications" {
    uuid id PK "UUIDv7"
    uuid tenant_id FK
    uuid recipient_membership_id FK "nullable, core.tenant_memberships"
    text recipient_address "nullable, mis. email atau webhook URL"
    text channel "email|in_app|webhook"
    text template_key "nullable"
    text title
    text body
    jsonb payload_json "link/entity_type/entity_id"
    text status "pending|sent|failed|read"
    timestamptz read_at "nullable"
    text error_message "nullable"
    text trace_id
    timestamptz created_at
    timestamptz updated_at
  }
  "core.cluster_leases" {
    text lease_key PK "e.g. scheduler:leader|outbox:sweeper"
    text holder_id "instance hostname+uuid"
    bigint fencing_token "monotonic counter"
    timestamptz acquired_at
    timestamptz expires_at
  }

  "core.workflow_instances" ||--o{ "core.approval_tasks" : "has"
  "core.approval_policies" ||--o{ "core.approval_tasks" : "governs"
```

---

## 2. Ekspansi Tabel v0.1 (Additive / Expand-Only)

| Tabel v0.1 | Kolom Baru | Tipe & Constraint | Tujuan |
|---|---|---|---|
| `core.sessions` | `active_org_unit_id` | `UUID NULL` | Menyimpan cabang aktif langsung di sesi agar konsisten lintas instance & SSE. |
| `core.sessions` | `impersonated_by_user_id` | `UUID NULL REFERENCES core.users(id)` | Identitas Admin asli saat mode impersonasi (`K9`) aktif. |
| `core.sessions` | `impersonation_reason` | `TEXT NULL` | Alasan wajib yang dimasukkan Admin saat memulai impersonasi. |
| `core.sessions` | `impersonation_expires_at` | `TIMESTAMPTZ NULL` | Batas waktu ketat sesi impersonasi (default ≤ 30 menit). |
| `core.audit_logs` | `actor_user_id` | `UUID NULL` | Diisi otomatis oleh trigger dari `NULLIF(pg_catalog.current_setting('app.actor_user_id', true), '')::uuid` saat impersonasi aktif; `NULL` untuk aksi normal. |

> [!IMPORTANT]
> Saat `impersonated_by_user_id IS NOT NULL`, `TxManager` wajib menyetel:
> - `set_config('app.user_id', targetUserID, true)`
> - `set_config('app.actor_user_id', adminUserID, true)`
>
> Sehingga seluruh evaluasi hak akses & RLS tetap mengikat pada user target, sementara audit log mencatat siapa pelaku sebenarnya.

---

## 3. Matriks Kebijakan RLS & Audit Trigger v0.2

| Tabel | RLS (`ENABLE` + `FORCE`) | Policy Membaca Global (`tenant_id IS NULL`) | Audit Trigger | Catatan Keamanan |
|---|---|---|---|---|
| `core.dynamic_configs` | **YA** | Ya (`SELECT` mengizinkan `tenant_id IS NULL` + `tenant_id = current_tenant`; `INSERT/UPDATE/DELETE` khusus `tenant_id = current_tenant`) | **YA** | Resolusi hierarkis `org_unit` → `tenant` → `global`. |
| `core.vault_secrets` | **YA** | Tidak (`tenant_id NOT NULL`) | **YA** | Kolom `ciphertext`, `nonce`, `encrypted_dek`, `dek_nonce` **wajib diredaksi** menjadi `"[REDACTED]"` pada trigger audit. |
| `core.workflow_definitions` | **YA** | Ya (`SELECT` mengizinkan `tenant_id IS NULL` untuk definisi global hasil code-seeder) | **YA** | Diisi oleh `Seeder` idempoten saat boot (`WithinSystemTx`). |
| `core.approval_policies` | **YA** | Tidak (`tenant_id NOT NULL`) | **YA** | Diedit live oleh Admin tenant; memicu `NOTIFY` invalidasi cache lintas instance (`K4`). |
| `core.workflow_instances` | **YA** | Tidak (`tenant_id NOT NULL`) | **YA** | Unique `(tenant_id, entity_type, entity_id) WHERE deleted_at IS NULL`. |
| `core.approval_tasks` | **YA** | Tidak (`tenant_id NOT NULL`) | **YA** | Composite FK `(tenant_id, instance_id)` & `(tenant_id, policy_id)` mencegah cross-tenant reference. |
| `core.notification_templates` | **YA** | Ya (`SELECT` mengizinkan `tenant_id IS NULL` untuk template bawaan) | **YA** | Override per-tenant dapat menimpa template global berdasarkan `(template_key, channel, locale)`. |
| `core.notifications` | **YA** | Tidak (`tenant_id NOT NULL`) | Tidak *(log delivery sendiri)* | Di-prune berkala sesuai retensi (mis. 90 hari untuk status `sent`/`read`). |
| `core.cluster_leases` | **TIDAK** | N/A (koordinasi sistem lintas-tenant) | Tidak | Hanya diakses via `WithinSystemTx` oleh `kernel/ha`. |

---

## 4. Ringkasan Constraint, Index, & Invariant Kunci

1. **Unik & Soft Delete (`NULLS NOT DISTINCT`):**
   - `core.dynamic_configs`: `UNIQUE NULLS NOT DISTINCT (tenant_id, org_unit_id, config_key) WHERE deleted_at IS NULL`
   - `core.vault_secrets`: `UNIQUE (tenant_id, secret_key) WHERE deleted_at IS NULL`
   - `core.workflow_definitions`: `UNIQUE NULLS NOT DISTINCT (tenant_id, workflow_key, def_version)`
   - `core.workflow_instances`: `UNIQUE (tenant_id, entity_type, entity_id) WHERE deleted_at IS NULL`
   - `core.notification_templates`: `UNIQUE NULLS NOT DISTINCT (tenant_id, template_key, channel, locale) WHERE deleted_at IS NULL`
2. **Composite Tenant-Safe Foreign Keys:**
   - `core.approval_tasks (tenant_id, instance_id)` → `core.workflow_instances (tenant_id, id)`
   - `core.approval_tasks (tenant_id, policy_id)` → `core.approval_policies (tenant_id, id)`
   - `core.approval_tasks (tenant_id, assignee_membership_id)` → `core.tenant_memberships (tenant_id, id)`
   - `core.approval_tasks (tenant_id, decided_by_membership_id)` → `core.tenant_memberships (tenant_id, id)`
   - `core.notifications (tenant_id, recipient_membership_id)` → `core.tenant_memberships (tenant_id, id)`
3. **Index Performa Operasional:**
   - Index pada seluruh kolom FK di atas.
   - `core.notifications (tenant_id, recipient_membership_id, status, created_at DESC)` untuk inbox lonceng real-time (`<NotificationBell />`) dan unread counter.
   - `core.approval_tasks (tenant_id, decision, required_role)` untuk antrean persetujuan cepat per role.
   - `core.audit_logs (tenant_id, actor_user_id, created_at DESC) WHERE actor_user_id IS NOT NULL` untuk filter cepat aksi impersonasi di Audit Log Viewer.
   - `core.sessions (user_id, revoked_at, expires_at)` untuk daftar sesi aktif (`K9`).
4. **Dampak ke `app_helpdesk` (Nol Tabel Baru):**
   - Tidak ada migrasi tabel baru di schema `app_helpdesk`.
   - `app_helpdesk.tickets.status` sudah bertipe `TEXT`; nilai baru `'pending_approval'` cukup divalidasi secara additive di definisi workflow `helpdesk.ticket` dan handler layanan (jika ada CHECK constraint status di v0.1, diperluas secara additive lewat `DROP CONSTRAINT` + `ADD CONSTRAINT ... NOT VALID` → `VALIDATE CONSTRAINT` sesuai pola expand/contract).
