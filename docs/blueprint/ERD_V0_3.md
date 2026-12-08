# Yggdrasil Engine — ERD Ekstensi Kernel v0.3 (Ekstensibilitas, SaaS & Report)

Dokumen ini mendefinisikan ekstensi skema PostgreSQL 17 untuk **v0.3**, melanjutkan [ERD_V0_1.md](ERD_V0_1.md) dan [ERD_V0_2.md](ERD_V0_2.md) dengan mematuhi `docs/rules/ENGINEERING_RULES.md`:
- **Expand/Contract Only (`K3`):** Seluruh ekspansi pada tabel lama (`core.tenants`, `core.files`, `core.audit_logs` trigger) bersifat additive murni.
- **Standar Tenant-Scoped:** `id UUIDv7` (`core.uuidv7()`), `ENABLE + FORCE ROW LEVEL SECURITY` dengan `NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid`, `version BIGINT`, `created_at`, `updated_at`, `deleted_at`, composite FK `(tenant_id, id)`, dan index eksplisit di seluruh kolom FK.
- **Redaksi Secret:** `core.audit_trigger_func()` memperluas daftar redaksi untuk `signing_secret_ciphertext` / material terenkripsi webhook agar tidak pernah bocor di `core.audit_logs`.

---

## 1. Diagram Relasi Entitas Tambahan v0.3 (`core.*`)

```mermaid
erDiagram
  "core.tenant_quotas" {
    uuid id PK "UUIDv7"
    uuid tenant_id FK "unique (tenant_id, metric_key) WHERE deleted_at IS NULL"
    text metric_key "api_requests|storage_bytes|active_users|jobs_enqueued|webhook_deliveries"
    bigint soft_limit
    bigint hard_limit
    text period "monthly|total"
    bigint version
    timestamptz created_at
    timestamptz updated_at
    timestamptz deleted_at
  }
  "core.tenant_usage_metrics" {
    uuid id PK "UUIDv7"
    uuid tenant_id FK
    text metric_key
    text period_key "e.g. 2026-12 or total"
    bigint current_value
    timestamptz updated_at
  }
  "core.webhook_endpoints" {
    uuid id PK "UUIDv7"
    uuid tenant_id FK
    text name
    text target_url
    text[] event_topics "e.g. helpdesk.ticket.*"
    uuid signing_secret_id FK "referensi ke core.vault_secrets (atau encrypted inline)"
    boolean is_active
    int timeout_ms
    int max_retries
    bigint version
    timestamptz created_at
    timestamptz updated_at
    uuid created_by "nullable"
    uuid updated_by "nullable"
    timestamptz deleted_at
  }
  "core.webhook_deliveries" {
    uuid id PK "UUIDv7"
    uuid tenant_id FK
    uuid endpoint_id FK "composite FK (tenant_id, endpoint_id)"
    text event_topic
    text idempotency_key
    jsonb payload_json
    text status "pending|delivered|retrying|dead_letter"
    int attempt_count
    int last_http_status "nullable"
    text last_error "nullable"
    timestamptz next_attempt_at "nullable"
    timestamptz delivered_at "nullable"
    text trace_id
    timestamptz created_at
    timestamptz updated_at
  }
  "core.custom_field_definitions" {
    uuid id PK "UUIDv7"
    uuid tenant_id FK
    text entity_type "e.g. helpdesk.ticket"
    text field_key "unique (tenant_id, entity_type, field_key) WHERE deleted_at IS NULL"
    text label
    text i18n_key "nullable"
    text field_type "text|number|decimal|bool|date|select|json"
    jsonb options_json "enum options, min/max, regex, default"
    boolean is_required
    int display_order
    boolean is_active
    bigint version
    timestamptz created_at
    timestamptz updated_at
    uuid created_by "nullable"
    uuid updated_by "nullable"
    timestamptz deleted_at
  }
  "core.bulk_jobs" {
    uuid id PK "UUIDv7"
    uuid tenant_id FK
    text job_kind "import|export"
    text entity_type
    text format "csv|xlsx|json"
    uuid source_file_id FK "nullable, core.files"
    uuid result_file_id FK "nullable, core.files"
    boolean dry_run
    text status "queued|running|completed|completed_with_errors|failed"
    int total_rows
    int processed_rows
    int success_rows
    int error_rows
    jsonb error_summary_json "sample / link error report"
    text trace_id
    bigint version
    timestamptz created_at
    timestamptz updated_at
    uuid created_by "nullable"
    timestamptz deleted_at
  }
  "core.entity_comments" {
    uuid id PK "UUIDv7"
    uuid tenant_id FK
    text entity_type
    uuid entity_id
    uuid parent_comment_id FK "nullable, composite FK (tenant_id, parent_comment_id)"
    uuid author_membership_id FK "composite FK (tenant_id, author_membership_id)"
    text body
    boolean is_internal
    bigint version
    timestamptz created_at
    timestamptz updated_at
    uuid created_by "nullable"
    uuid updated_by "nullable"
    timestamptz deleted_at
  }
  "core.entity_attachments" {
    uuid id PK "UUIDv7"
    uuid tenant_id FK
    text entity_type
    uuid entity_id
    uuid file_id FK "composite FK (tenant_id, file_id)"
    uuid uploaded_by_membership_id FK "composite FK (tenant_id, uploaded_by_membership_id)"
    timestamptz created_at
    timestamptz deleted_at
  }
  "core.entity_activities" {
    uuid id PK "UUIDv7"
    uuid tenant_id FK
    text entity_type
    uuid entity_id
    uuid actor_membership_id FK "nullable"
    text activity_type "created|updated|transition|comment|attachment"
    text summary
    jsonb metadata_json
    text trace_id
    timestamptz created_at
  }
  "core.report_definitions" {
    uuid id PK "UUIDv7"
    uuid tenant_id FK "nullable = system template"
    text report_key "unique NULLS NOT DISTINCT (tenant_id, report_key) WHERE deleted_at IS NULL"
    text name
    text entity_type "nullable"
    jsonb definition_json "paper(A4/Letter/Thermal80mm), unit:mm, margins, ruler/guides, blocks"
    boolean is_active
    bigint version
    timestamptz created_at
    timestamptz updated_at
    uuid created_by "nullable"
    uuid updated_by "nullable"
    timestamptz deleted_at
  }
  "core.report_runs" {
    uuid id PK "UUIDv7"
    uuid tenant_id FK
    uuid report_definition_id FK "composite FK atau global check"
    text output_format "pdf|xlsx|csv"
    jsonb query_params_json
    uuid output_file_id FK "nullable, core.files"
    text status "queued|running|completed|failed"
    text error_message "nullable"
    text trace_id
    timestamptz created_at
    timestamptz updated_at
    uuid created_by "nullable"
  }

  "core.webhook_endpoints" ||--o{ "core.webhook_deliveries" : "dispatches"
  "core.entity_comments" ||--o{ "core.entity_comments" : "replies"
  "core.files" ||--o{ "core.entity_attachments" : "linked_as"
  "core.files" ||--o{ "core.bulk_jobs" : "processes"
  "core.report_definitions" ||--o{ "core.report_runs" : "executes"
```

---

## 2. Ekspansi Tabel v0.1/v0.2 (Additive / Expand-Only)

| Tabel Lama | Kolom Baru | Tipe & Constraint | Tujuan |
|---|---|---|---|
| `core.tenants` | `suspended_at` | `TIMESTAMPTZ NULL` | Menandai waktu suspensi tenant (`K5`). |
| `core.tenants` | `suspension_reason` | `TEXT NULL` | Alasan suspensi untuk audit & tampilan error. |
| `core.tenants` | `purge_scheduled_at` | `TIMESTAMPTZ NULL` | Jadwal penghapusan permanen terverifikasi. |
| `core.files` | `scan_status` | `TEXT NOT NULL DEFAULT 'pending'` (`CHECK IN ('pending','clean','quarantined','skipped')`) | Status hasil `FileScanner` (`K13`). |
| `core.files` | `scanned_at` | `TIMESTAMPTZ NULL` | Waktu selesai pemindaian virus. |
| `core.files` | `thumbnail_object_key` | `TEXT NULL` | Object key thumbnail hasil pemrosesan gambar. |

---

## 3. Matriks Kebijakan RLS & Audit Trigger v0.3

- **Semua 11 tabel baru di atas** mengaktifkan `ENABLE ROW LEVEL SECURITY` dan `FORCE ROW LEVEL SECURITY` dengan `NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid`.
- `core.report_definitions` mendukung read-only global template (`tenant_id IS NULL` untuk `SELECT`, dan write `tenant_id IS NULL` khusus `principal_type = 'System'` seperti pola `core.workflow_definitions`).
- **Audit Trigger:** Diaktifkan pada `tenant_quotas`, `webhook_endpoints`, `custom_field_definitions`, `entity_comments`, dan `report_definitions` (sementara `webhook_deliveries`, `entity_activities`, `tenant_usage_metrics`, `report_runs` adalah tabel append-only/operasional bervolume tinggi dengan `trace_id` bawaan).
- **Index FK & Performa Kunci:**
  - `core.webhook_deliveries (tenant_id, status, next_attempt_at)` untuk worker retry.
  - `core.entity_comments (tenant_id, entity_type, entity_id, created_at)` & `core.entity_activities (tenant_id, entity_type, entity_id, created_at DESC)` untuk timeline kolaborasi.
  - `core.tenant_usage_metrics UNIQUE (tenant_id, metric_key, period_key)` untuk upsert atomik counter metering.
