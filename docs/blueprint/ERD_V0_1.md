# Yggdrasil Engine — ERD Inti Kernel v0.1 & Skema Referensi Helpdesk

Dokumen ini mendefinisikan struktur skema PostgreSQL 17 untuk **v0.1 Walking Skeleton**, mengadopsi seluruh temuan terverifikasi dari `v0.0-spike-report.md`:
- Fungsi `core.uuidv7()` dengan `SET search_path = pg_catalog` (hingga Postgres 18+ tersedia).
- `core.users` berada **di luar RLS** (identitas global); seluruh tabel bisnis dan `tenant_memberships` memakai `ENABLE` + `FORCE ROW LEVEL SECURITY`.
- Policy RLS memakai `NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid` agar `WithinSystemTx` (`''`) atau session kosong *fail-closed* (`0` baris / `SQLSTATE 42501`).
- `deleted_at IS NULL` diletakkan di query `sqlc` dan partial unique index — **bukan** di RLS `USING`, agar soft delete (`UPDATE ... SET deleted_at = now()`) tidak ditolak `WITH CHECK`.
- `core.audit_logs` memakai kolom `seq BIGINT GENERATED ALWAYS AS IDENTITY` untuk urutan replay deterministik dan redaksi kolom sensitif pada fungsi trigger.

---

## 1. Diagram Relasi Entitas (`core` & `app_helpdesk`)

```mermaid
erDiagram
  "core.users" {
    uuid id PK "UUIDv7"
    text email UK
    text password_hash
    text display_name
    text locale
    text timezone
    timestamptz deleted_at
  }
  "core.tenants" {
    uuid id PK "UUIDv7"
    text slug UK
    text name
    text status "active|suspended"
    jsonb theme_tokens
    bigint version
    timestamptz deleted_at
  }
  "core.org_units" {
    uuid id PK "UUIDv7"
    uuid tenant_id FK
    uuid parent_id FK "nullable"
    text kind "company|branch|division"
    text code
    text name
    ltree path
    bigint version
    timestamptz deleted_at
  }
  "core.tenant_memberships" {
    uuid id PK "UUIDv7"
    uuid tenant_id FK
    uuid user_id FK
    uuid default_org_unit_id FK "nullable"
    text[] roles "1-hop Cedar roles"
    text status "active|invited|disabled"
    bigint version
    timestamptz deleted_at
  }
  "core.sessions" {
    uuid id PK "UUIDv7"
    uuid user_id FK
    uuid active_tenant_id FK "nullable"
    text token_hash UK
    timestamptz expires_at
    timestamptz revoked_at
  }
  "core.cedar_policies" {
    uuid id PK "UUIDv7"
    uuid tenant_id FK "nullable = global"
    text policy_id UK
    text cedar_text
    boolean is_active
    bigint version
  }
  "core.audit_logs" {
    bigint seq PK "IDENTITY"
    uuid id "UUIDv7"
    uuid tenant_id
    uuid user_id
    text principal_type "User|ServiceAccount|System"
    text trace_id
    text schema_name
    text table_name
    uuid record_id
    text action "INSERT|UPDATE|DELETE"
    jsonb old_data
    jsonb new_data
    timestamptz created_at
  }
  "core.outbox_events" {
    uuid id PK "UUIDv7"
    uuid tenant_id
    text topic
    text idempotency_key
    bytea payload
    text trace_id
    timestamptz published_at
    timestamptz created_at
  }
  "core.sequences" {
    uuid id PK "UUIDv7"
    uuid tenant_id
    uuid org_unit_id "nullable"
    text scope_key "e.g. helpdesk.ticket:2026"
    text prefix "e.g. TKT-2026-"
    bigint current_value
    int pad_length
  }
  "core.reference_registry" {
    uuid id PK "UUIDv7"
    uuid tenant_id
    text source_module
    text source_entity
    uuid source_id
    text target_entity
    uuid target_id
  }
  "core.files" {
    uuid id PK "UUIDv7"
    uuid tenant_id
    text storage_driver
    text object_key
    text filename
    text mime_type
    bigint size_bytes
    text sha256
    bigint version
    timestamptz deleted_at
  }
  "app_helpdesk.tickets" {
    uuid id PK "UUIDv7"
    uuid tenant_id
    uuid org_unit_id "branch"
    text ticket_no UK "via SequenceService"
    text title
    text description
    text status "open|in_progress|resolved|closed"
    int priority
    bigint estimated_cost_minor "int64 minor units"
    uuid requester_id "core.users"
    uuid assignee_id "core.users nullable"
    uuid attachment_file_id "core.files nullable"
    bigint version
    timestamptz deleted_at
  }
  "app_helpdesk.ticket_comments" {
    uuid id PK "UUIDv7"
    uuid tenant_id
    uuid ticket_id FK
    uuid author_id "core.users"
    text body
    bigint version
    timestamptz deleted_at
  }

  "core.users" ||--o{ "core.tenant_memberships" : "has"
  "core.tenants" ||--o{ "core.tenant_memberships" : "scopes"
  "core.tenants" ||--o{ "core.org_units" : "contains"
  "core.org_units" ||--o{ "core.org_units" : "parent_of"
  "core.users" ||--o{ "core.sessions" : "holds"
  "app_helpdesk.tickets" ||--o{ "app_helpdesk.ticket_comments" : "has"
```

---

## 2. Pengelompokan Schema & Kebijakan RLS

| Schema | Tabel | RLS | Catatan Desain |
|---|---|---|---|
| `core` | `users` | **Tidak** | Identitas global. Trigger audit memakai daftar redaksi (`password_hash` tidak pernah masuk `audit_logs`). |
| `core` | `sessions` | **Tidak** | Dikelola oleh Kernel Authn (`ygg_auth` / `TxManager` system context). |
| `core` | `tenants` | **Ya** *(read by membership / admin)* | Menyimpan konfigurasi tema `--ygg-*` per tenant. |
| `core` | `org_units` | **Ya** (`tenant_id`) | Memakai `ltree` + `parent_id` untuk hierarki `tenant → company → branch` (`#22`). |
| `core` | `tenant_memberships` | **Ya** (`tenant_id`) | Menghubungkan `user_id` ↔ `tenant_id` ↔ `org_unit_id` + 1-hop `roles[]` untuk Cedar. |
| `core` | `cedar_policies` | **Ya** (`tenant_id IS NULL OR tenant_id = current_tenant`) | Kebijakan global (read-only bagi tenant) + kebijakan kustom per tenant. |
| `core` | `audit_logs` | **Ya** (`tenant_id`) | `ygg_app` hanya punya hak `SELECT`; penulisan hanya lewat trigger `SECURITY DEFINER` (`REVOKE ALL` dari `PUBLIC`). |
| `core` | `outbox_events` | **Ya** (`tenant_id`) | Diisi di dalam transaksi `TxManager` yang sama dengan mutasi bisnis; di-publish worker via `LISTEN/NOTIFY` + polling fallback. |
| `core` | `sequences` | **Ya** (`tenant_id`) | Counter atomik (`UPDATE ... SET current_value = current_value + 1 RETURNING`) untuk penomoran dokumen per tenant/cabang/tahun. |
| `core` | `reference_registry` | **Ya** (`tenant_id`) | Mencatat ketergantungan lintas-modul (`#28`) untuk memblokir hard delete jika target masih direferensikan. |
| `core` | `files` | **Ya** (`tenant_id`) | Metadata file upload; payload disimpan lewat `StorageDriver` (lokal di v0.1, S3 di adapter). |
| `core` | `seeder_history` | **Tidak** | Mencatat versi & checksum Idempotent Seeder (app boot & per-tenant). |
| `core` | `river_*` | **Tidak** | Tabel internal antrean background job (`#5` River). |
| `app_helpdesk` | `tickets`, `ticket_comments` | **Ya** (`FORCE RLS`) | Contoh modul bisnis aplikasi; tidak boleh `JOIN` ke modul bisnis lain selain entitas `core`. |

---

## 3. Konvensi Kolom & Index Wajib Tiap Tabel Bisnis
1. `id UUID PRIMARY KEY DEFAULT core.uuidv7()`
2. `tenant_id UUID NOT NULL`
3. `version BIGINT NOT NULL DEFAULT 1` (optimistic locking: `UPDATE ... WHERE id = $1 AND version = $2`)
4. `created_at TIMESTAMPTZ NOT NULL DEFAULT now()`
5. `updated_at TIMESTAMPTZ NOT NULL DEFAULT now()`
6. `deleted_at TIMESTAMPTZ` (soft delete; partial unique index selalu menambahkan `WHERE deleted_at IS NULL`)
7. Trigger `audit_trigger_func()` terpasang pada `AFTER INSERT OR UPDATE OR DELETE`.

---

## 4. Peran Database (Least Privilege)
- **`ygg_migrator`**: pemilik skema, hanya dipakai saat menjalankan migrasi (`ygg migrate`).
- **`ygg_app`**: dipakai runtime aplikasi (`NOBYPASSRLS`, `REVOKE CREATE ON SCHEMA public`, `REVOKE TEMP`, `SELECT`-only pada `core.audit_logs`).
