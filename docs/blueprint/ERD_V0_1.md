# Yggdrasil Engine — ERD Inti Kernel v0.1 & Skema Referensi Helpdesk

Dokumen ini mendefinisikan struktur skema PostgreSQL 17 untuk **v0.1 Walking Skeleton** (Revisi 3 — hardening integritas data sebelum implementasi backend), mengadopsi seluruh temuan dari `v0.0-spike-report.md`:
- Fungsi `core.uuidv7()` dengan `SET search_path = pg_catalog` (hingga Postgres 18+ tersedia).
- `core.users`, `core.sessions`, `core.auth_tokens`, dan `core.seeder_history` berada **di luar RLS**; seluruh tabel ber-`tenant_id` lainnya memakai `ENABLE` + `FORCE ROW LEVEL SECURITY`.
- Policy RLS memakai `NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid` agar `WithinSystemTx` (`''`) atau session kosong *fail-closed* (`0` baris / `SQLSTATE 42501`).
- `deleted_at IS NULL` diletakkan di query `sqlc` dan partial unique index — **bukan** di RLS `USING`, agar soft delete (`UPDATE ... SET deleted_at = now()`) tidak ditolak `WITH CHECK`.
- `core.audit_logs` memakai kolom `seq BIGINT GENERATED ALWAYS AS IDENTITY` untuk urutan replay deterministik dan redaksi kolom sensitif pada fungsi trigger.

### Ringkasan Perubahan Revisi 3
| # | Perubahan | Alasan |
|---|---|---|
| R3-1 | `core.sequences`: unique `NULLS NOT DISTINCT (tenant_id, org_unit_id, scope_key)` | Mencegah counter dobel saat `org_unit_id IS NULL` (nomor dokumen kembar). |
| R3-2 | `core.cedar_policies`: unique `NULLS NOT DISTINCT (tenant_id, policy_id) WHERE deleted_at IS NULL` | `policy_id` sebelumnya unik global & bentrok dengan soft delete. |
| R3-3 | `core.users.email` & `core.tenants.slug`: unique pada `lower(...)` + CHECK format slug | Mencegah akun/tenant dobel beda huruf besar-kecil. |
| R3-4 | `tickets` & `ticket_comments` merujuk `core.tenant_memberships` (bukan `core.users`) via composite FK | Mencegah tiket di-assign ke user yang bukan anggota tenant. |
| R3-5 | Owner trigger audit wajib `BYPASSRLS` (atau policy `INSERT` khusus) | `FORCE RLS` tetap berlaku bagi owner fungsi `SECURITY DEFINER`. |
| R3-6 | Policy RLS `core.tenants` memakai fungsi helper `core.is_tenant_member()` (`SECURITY DEFINER STABLE`) | Menghindari rekursi RLS & join lambat ke `tenant_memberships`. |
| R3-7 | Trigger `core.org_units_maintain_path()` | Menjaga konsistensi `path` ↔ `parent_id`, mencegah siklus, validasi hierarki `kind`, propagasi pemindahan subtree. |
| R3-8 | `core.seeder_history`: tambah `tenant_id` nullable + unique `NULLS NOT DISTINCT (seeder_key, tenant_id)` | Seeder per-tenant butuh scope. |
| R3-9 | Index pada seluruh kolom FK | PostgreSQL tidak membuat index FK otomatis (seq scan & lock contention). |
| R3-10 | `core.reference_registry`: unique `(tenant_id, source_entity, source_id, target_entity, target_id)` | Mencegah registrasi dobel. |
| R3-11 | `app_helpdesk.tickets.currency_code CHAR(3)` | Nilai uang wajib disertai mata uang (ISO 4217). |
| R3-12 | Tabel baru `core.service_accounts` & `core.api_keys` | `principal_type = 'ServiceAccount'` butuh entitas nyata. |
| R3-13 | Tabel baru `core.auth_tokens` | Penyimpanan token undangan, verifikasi email, & reset password. |
| R3-14 | `core.sessions.ip_address` bertipe `INET` | Validasi & query subnet native. |
| R3-15 | `core.group_members`: tambah `version`, `updated_at`, `updated_by` | Optimistic locking saat `role_in_group` berubah. |
| R3-16 | Tabel baru `app_helpdesk.ticket_attachments` (menggantikan `tickets.attachment_file_id`) | Satu tiket dapat memiliki banyak lampiran. |
| R3-17 | Kebijakan retensi & pseudonimisasi PII (lihat §6) | Pertumbuhan `outbox_events`/`sessions` & kepatuhan UU PDP. |
| R3-18 | Tabel katalog `core.permissions` & `core.roles` | Katalog master permission per modul & definisi role (sistem/custom tenant) untuk Admin Console UI & validasi kode role Cedar. |

---

## 1. Diagram Relasi Entitas (`core` & `app_helpdesk`)

```mermaid
erDiagram
  "core.users" {
    uuid id PK "UUIDv7"
    text email UK "unique lower(email) WHERE deleted_at IS NULL"
    text password_hash
    text display_name
    text phone "nullable"
    text description "bio / catatan profil global"
    text avatar_url "nullable"
    text locale
    text timezone
    boolean is_active
    timestamptz email_verified_at "nullable"
    timestamptz last_login_at "nullable"
    bigint version
    timestamptz created_at
    timestamptz updated_at
    timestamptz deleted_at
  }
  "core.tenants" {
    uuid id PK "UUIDv7"
    text slug UK "unique lower(slug) WHERE deleted_at IS NULL"
    text name
    text status "active|suspended"
    jsonb theme_tokens
    bigint version
    timestamptz created_at
    timestamptz updated_at
    uuid created_by "nullable"
    uuid updated_by "nullable"
    timestamptz deleted_at
  }
  "core.org_units" {
    uuid id PK "UUIDv7"
    uuid tenant_id FK
    uuid parent_id FK "nullable"
    text kind "company|branch|division|department"
    text code
    text name
    text description "nullable"
    ltree path "dijaga trigger"
    bigint version
    timestamptz created_at
    timestamptz updated_at
    uuid created_by "nullable"
    uuid updated_by "nullable"
    timestamptz deleted_at
  }
  "core.tenant_memberships" {
    uuid id PK "UUIDv7"
    uuid tenant_id FK
    uuid user_id FK
    uuid default_org_unit_id FK "nullable"
    text job_title "nullable"
    text description "catatan peran/jabatan di tenant"
    text[] roles "1-hop Cedar roles"
    text status "active|invited|disabled"
    bigint version
    timestamptz created_at
    timestamptz updated_at
    uuid created_by "nullable"
    uuid updated_by "nullable"
    timestamptz deleted_at
  }
  "core.groups" {
    uuid id PK "UUIDv7"
    uuid tenant_id FK
    uuid org_unit_id FK "nullable"
    text code
    text name
    text description "nullable"
    text[] roles "group-level Cedar roles"
    bigint version
    timestamptz created_at
    timestamptz updated_at
    uuid created_by "nullable"
    uuid updated_by "nullable"
    timestamptz deleted_at
  }
  "core.group_members" {
    uuid id PK "UUIDv7"
    uuid tenant_id FK
    uuid group_id FK
    uuid membership_id FK
    text role_in_group "lead|member"
    bigint version
    timestamptz created_at
    timestamptz updated_at
    uuid created_by "nullable"
    uuid updated_by "nullable"
    timestamptz deleted_at
  }
  "core.permissions" {
    text code PK "e.g. helpdesk.ticket.create"
    text module "core|app_helpdesk"
    text resource "ticket|user|org_unit"
    text action "read|create|update|delete|approve"
    text description
    timestamptz created_at
  }
  "core.roles" {
    uuid id PK "UUIDv7"
    uuid tenant_id FK "nullable = system role"
    text code "unique NULLS NOT DISTINCT (tenant_id, code)"
    text name
    text description "nullable"
    boolean is_system
    text[] permission_codes "references core.permissions.code"
    bigint version
    timestamptz created_at
    timestamptz updated_at
    uuid created_by "nullable"
    uuid updated_by "nullable"
    timestamptz deleted_at
  }
  "core.service_accounts" {
    uuid id PK "UUIDv7"
    uuid tenant_id FK
    text name
    text description "nullable"
    text[] roles "Cedar roles"
    boolean is_active
    bigint version
    timestamptz created_at
    timestamptz updated_at
    uuid created_by "nullable"
    uuid updated_by "nullable"
    timestamptz deleted_at
  }
  "core.api_keys" {
    uuid id PK "UUIDv7"
    uuid tenant_id FK
    uuid service_account_id FK
    text name
    text key_prefix "ditampilkan di UI, mis. ygg_live_ab12"
    text key_hash UK
    text[] scopes
    timestamptz expires_at "nullable"
    timestamptz last_used_at "nullable"
    timestamptz revoked_at "nullable"
    timestamptz created_at
    uuid created_by "nullable"
  }
  "core.sessions" {
    uuid id PK "UUIDv7"
    uuid user_id FK
    uuid active_tenant_id FK "nullable"
    text token_hash UK
    text refresh_token_hash UK "nullable"
    text user_agent "nullable"
    inet ip_address "nullable"
    timestamptz last_seen_at "nullable"
    timestamptz expires_at
    timestamptz revoked_at
    timestamptz created_at
  }
  "core.auth_tokens" {
    uuid id PK "UUIDv7"
    uuid user_id FK
    uuid tenant_id FK "nullable, untuk invite"
    text purpose "email_verify|password_reset|invite"
    text token_hash UK
    timestamptz expires_at
    timestamptz consumed_at "nullable"
    timestamptz created_at
    uuid created_by "nullable"
  }
  "core.cedar_policies" {
    uuid id PK "UUIDv7"
    uuid tenant_id FK "nullable = global"
    text policy_id "unique NULLS NOT DISTINCT (tenant_id, policy_id)"
    text name
    text description "nullable"
    text cedar_text
    boolean is_active
    bigint version
    timestamptz created_at
    timestamptz updated_at
    uuid created_by "nullable"
    uuid updated_by "nullable"
    timestamptz deleted_at
  }
  "core.audit_logs" {
    bigint seq PK "IDENTITY, PK (seq, created_at)"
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
    timestamptz created_at "partition key"
  }
  "core.outbox_events" {
    uuid id PK "UUIDv7"
    uuid tenant_id
    text topic
    text idempotency_key
    bytea payload
    text trace_id
    text status "pending|published|dead_letter"
    int attempts "default 0"
    timestamptz next_attempt_at
    text last_error "nullable"
    timestamptz published_at "nullable"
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
    timestamptz created_at
    timestamptz updated_at
  }
  "core.reference_registry" {
    uuid id PK "UUIDv7"
    uuid tenant_id
    text source_module
    text source_entity
    uuid source_id
    text target_entity
    uuid target_id
    timestamptz created_at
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
    timestamptz created_at
    timestamptz updated_at
    uuid created_by "nullable"
    uuid updated_by "nullable"
    timestamptz deleted_at
  }
  "core.seeder_history" {
    uuid id PK "UUIDv7"
    text seeder_key "unique NULLS NOT DISTINCT (seeder_key, tenant_id)"
    uuid tenant_id "nullable = global seeder"
    text checksum
    timestamptz applied_at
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
    char currency_code "CHAR(3) ISO 4217"
    uuid requester_membership_id "core.tenant_memberships"
    uuid assignee_membership_id "core.tenant_memberships nullable"
    bigint version
    timestamptz created_at
    timestamptz updated_at
    uuid created_by "nullable"
    uuid updated_by "nullable"
    timestamptz deleted_at
  }
  "app_helpdesk.ticket_comments" {
    uuid id PK "UUIDv7"
    uuid tenant_id
    uuid ticket_id FK
    uuid author_membership_id "core.tenant_memberships"
    text body
    bigint version
    timestamptz created_at
    timestamptz updated_at
    uuid created_by "nullable"
    uuid updated_by "nullable"
    timestamptz deleted_at
  }
  "app_helpdesk.ticket_attachments" {
    uuid id PK "UUIDv7"
    uuid tenant_id
    uuid ticket_id FK
    uuid file_id FK "core.files"
    timestamptz created_at
    uuid created_by "nullable"
    timestamptz deleted_at
  }

  "core.users" ||--o{ "core.tenant_memberships" : "has"
  "core.tenants" ||--o{ "core.tenant_memberships" : "scopes"
  "core.tenants" ||--o{ "core.org_units" : "contains"
  "core.org_units" ||--o{ "core.org_units" : "parent_of"
  "core.org_units" ||--o{ "core.tenant_memberships" : "default_unit"
  "core.tenants" ||--o{ "core.groups" : "owns"
  "core.org_units" ||--o{ "core.groups" : "scopes"
  "core.groups" ||--o{ "core.group_members" : "has"
  "core.tenant_memberships" ||--o{ "core.group_members" : "joins"
  "core.tenants" ||--o{ "core.roles" : "defines"
  "core.tenants" ||--o{ "core.service_accounts" : "owns"
  "core.service_accounts" ||--o{ "core.api_keys" : "issues"
  "core.users" ||--o{ "core.sessions" : "holds"
  "core.users" ||--o{ "core.auth_tokens" : "receives"
  "core.tenant_memberships" ||--o{ "app_helpdesk.tickets" : "requests"
  "core.tenant_memberships" ||--o{ "app_helpdesk.ticket_comments" : "writes"
  "app_helpdesk.tickets" ||--o{ "app_helpdesk.ticket_comments" : "has"
  "app_helpdesk.tickets" ||--o{ "app_helpdesk.ticket_attachments" : "has"
  "core.files" ||--o{ "app_helpdesk.ticket_attachments" : "attached_as"
```

---

## 2. Pengelompokan Schema & Kebijakan RLS

| Schema | Tabel | RLS | Catatan Desain |
|---|---|---|---|
| `core` | `users` | **Tidak** | Identitas global. Email unik case-insensitive (`lower(email)`). Trigger audit memakai daftar redaksi (`password_hash` tidak pernah masuk `audit_logs`). |
| `core` | `sessions` | **Tidak** | Dikelola Kernel Authn (`TxManager` system context); `ip_address INET`. Validasi `active_tenant_id` harus tenant tempat user punya membership aktif (dicek di service Authn). |
| `core` | `auth_tokens` | **Tidak** | Token sekali pakai (`email_verify`, `password_reset`, `invite`); hanya `token_hash` yang disimpan; `consumed_at` diisi saat dipakai. |
| `core` | `tenants` | **Ya** *(read by membership / admin)* | Policy memakai `core.is_tenant_member(id)` (`SECURITY DEFINER STABLE`) agar tidak rekursif ke RLS `tenant_memberships`. |
| `core` | `org_units` | **Ya** (`tenant_id`) | `ltree` + `parent_id` untuk hierarki `tenant → company → branch → division → department`; dijaga trigger `core.org_units_maintain_path()`. |
| `core` | `tenant_memberships` | **Ya** (`tenant_id`) | Menghubungkan `user_id` ↔ `tenant_id` ↔ `default_org_unit_id` + `job_title`, `description`, & 1-hop `roles[]` untuk Cedar. Menjadi rujukan aktor bisnis di modul aplikasi. |
| `core` | `groups` | **Ya** (`tenant_id`) | Grup fungsional lintas cabang/department; unik `(tenant_id, code) WHERE deleted_at IS NULL`. |
| `core` | `group_members` | **Ya** (`tenant_id`) | Relasi N:M `tenant_memberships` ↔ `groups`; unik `(tenant_id, group_id, membership_id) WHERE deleted_at IS NULL`. |
| `core` | `permissions` | **Tidak** | Katalog global aksi/permission per modul (`code` PK, mis. `helpdesk.ticket.create`); diisi lewat seeder modul. |
| `core` | `roles` | **Ya** (`tenant_id IS NULL OR tenant_id = current_tenant`) | Katalog role bawaan sistem (`is_system = true`, `tenant_id IS NULL`) dan custom role per-tenant; menyimpan `permission_codes[]` yang disinkronkan ke `cedar_policies`. |
| `core` | `service_accounts` | **Ya** (`tenant_id`) | Principal non-manusia (integrasi/bot) dengan `roles[]` Cedar sendiri. |
| `core` | `api_keys` | **Ya** (`tenant_id`) | Kredensial `service_accounts`; hanya `key_hash` disimpan, `key_prefix` untuk identifikasi di UI. Lookup autentikasi dilakukan di system context. |
| `core` | `cedar_policies` | **Ya** (`tenant_id IS NULL OR tenant_id = current_tenant`) | Kebijakan global read-only bagi tenant; `policy_id` unik per tenant. |
| `core` | `audit_logs` | **Ya** (`tenant_id`) | `ygg_app` hanya `SELECT`; penulisan lewat trigger `SECURITY DEFINER` yang owner-nya `BYPASSRLS` (lihat §5.5). |
| `core` | `outbox_events` | **Ya** (`tenant_id`) | Diisi di transaksi `TxManager` yang sama dengan mutasi bisnis; di-publish worker via `LISTEN/NOTIFY` + polling fallback, dengan retry/backoff & `dead_letter`. |
| `core` | `sequences` | **Ya** (`tenant_id`) | Counter atomik (`UPDATE ... SET current_value = current_value + 1 RETURNING`) per tenant/cabang/tahun. |
| `core` | `reference_registry` | **Ya** (`tenant_id`) | Ketergantungan lintas-modul (`#28`) untuk memblokir hard delete jika target masih direferensikan. |
| `core` | `files` | **Ya** (`tenant_id`) | Metadata file upload; payload lewat `StorageDriver` (lokal di v0.1, S3 di adapter). |
| `core` | `seeder_history` | **Tidak** | Versi & checksum Idempotent Seeder; `tenant_id IS NULL` = seeder global. |
| `core` | `river_*` | **Tidak** | Tabel internal antrean background job (`#5` River). |
| `app_helpdesk` | `tickets`, `ticket_comments`, `ticket_attachments` | **Ya** (`FORCE RLS`) | Contoh modul bisnis; aktor merujuk `core.tenant_memberships`; tidak boleh `JOIN` ke modul bisnis lain selain entitas `core`. |

---

## 3. Konvensi Kolom & Index Wajib Tiap Tabel Bisnis
1. `id UUID PRIMARY KEY DEFAULT core.uuidv7()`
2. `tenant_id UUID NOT NULL`
3. `version BIGINT NOT NULL DEFAULT 1` (optimistic locking: `UPDATE ... WHERE id = $1 AND version = $2`), dinaikkan otomatis oleh trigger.
4. `created_at TIMESTAMPTZ NOT NULL DEFAULT now()` & `updated_at TIMESTAMPTZ NOT NULL DEFAULT now()` (`updated_at` diisi trigger).
5. `created_by UUID` & `updated_by UUID` *(nullable untuk aksi `System`/seeder)*
6. `deleted_at TIMESTAMPTZ` (soft delete; partial unique index selalu menambahkan `WHERE deleted_at IS NULL`)
7. Trigger `audit_trigger_func()` terpasang pada `AFTER INSERT OR UPDATE OR DELETE`.
8. Setiap kolom FK memiliki index (lihat §5.3).

---

## 4. Peran Database (Least Privilege)
- **`ygg_migrator`**: pemilik skema, hanya dipakai saat menjalankan migrasi (`ygg migrate`).
- **`ygg_app`**: dipakai runtime aplikasi (`NOBYPASSRLS`, `REVOKE CREATE ON SCHEMA public`, `REVOKE TEMP`, `SELECT`-only pada `core.audit_logs`).
- **`ygg_audit_writer`**: role `NOLOGIN BYPASSRLS` yang menjadi owner `audit_trigger_func()` (`SECURITY DEFINER`); hanya punya hak `INSERT` pada `core.audit_logs`.

---

## 5. Jaminan Integritas & Index Produksi PostgreSQL 17
1. **Composite Tenant-Safe Foreign Key `(tenant_id, id)`**:
   - Tabel induk ber-RLS (`org_units`, `groups`, `tenant_memberships`, `service_accounts`, `files`, `tickets`) memiliki `UNIQUE (tenant_id, id)`.
   - Relasi dalam tenant memakai **composite FK**:
     - `org_units.(tenant_id, parent_id) → org_units.(tenant_id, id)`
     - `tenant_memberships.(tenant_id, default_org_unit_id) → org_units.(tenant_id, id)`
     - `groups.(tenant_id, org_unit_id) → org_units.(tenant_id, id)`
     - `group_members.(tenant_id, group_id) → groups.(tenant_id, id)` & `group_members.(tenant_id, membership_id) → tenant_memberships.(tenant_id, id)`
     - `api_keys.(tenant_id, service_account_id) → service_accounts.(tenant_id, id)`
     - `tickets.(tenant_id, org_unit_id) → org_units.(tenant_id, id)`, `tickets.(tenant_id, requester_membership_id)` & `tickets.(tenant_id, assignee_membership_id) → tenant_memberships.(tenant_id, id)`
     - `ticket_comments.(tenant_id, ticket_id) → tickets.(tenant_id, id)` & `ticket_comments.(tenant_id, author_membership_id) → tenant_memberships.(tenant_id, id)`
     - `ticket_attachments.(tenant_id, ticket_id) → tickets.(tenant_id, id)` & `ticket_attachments.(tenant_id, file_id) → files.(tenant_id, id)`
2. **Unique Constraint Khusus**:
   - `core.users`: `UNIQUE (lower(email)) WHERE deleted_at IS NULL`.
   - `core.tenants`: `UNIQUE (lower(slug)) WHERE deleted_at IS NULL` + `CHECK (slug ~ '^[a-z0-9][a-z0-9-]{1,62}$')`.
   - `core.sequences`: `UNIQUE NULLS NOT DISTINCT (tenant_id, org_unit_id, scope_key)`.
   - `core.cedar_policies`: `UNIQUE NULLS NOT DISTINCT (tenant_id, policy_id) WHERE deleted_at IS NULL`.
   - `core.seeder_history`: `UNIQUE NULLS NOT DISTINCT (seeder_key, tenant_id)`.
   - `core.reference_registry`: `UNIQUE (tenant_id, source_entity, source_id, target_entity, target_id)`.
   - `app_helpdesk.ticket_attachments`: `UNIQUE (tenant_id, ticket_id, file_id) WHERE deleted_at IS NULL`.
3. **Index Kolom FK** (PostgreSQL tidak membuatnya otomatis):
   - `org_units(tenant_id, parent_id)`, `tenant_memberships(user_id)`, `tenant_memberships(tenant_id, default_org_unit_id)`, `groups(tenant_id, org_unit_id)`, `group_members(tenant_id, membership_id)`, `api_keys(tenant_id, service_account_id)`, `sessions(user_id)`, `sessions(active_tenant_id)`, `auth_tokens(user_id)`, `sequences(tenant_id, org_unit_id)`, `tickets(tenant_id, org_unit_id)`, `tickets(tenant_id, requester_membership_id)`, `tickets(tenant_id, assignee_membership_id)`, `ticket_comments(tenant_id, ticket_id)`, `ticket_comments(tenant_id, author_membership_id)`, `ticket_attachments(tenant_id, file_id)`.
4. **Partisi Bulanan `core.audit_logs`**:
   - `PARTITION BY RANGE (created_at)` sejak migrasi awal v0.1, dengan `PRIMARY KEY (seq, created_at)`, sehingga arsip/retensi UU PDP (`K6`) dapat dilakukan lewat `DETACH/DROP PARTITION` tanpa *downtime*.
5. **Trigger Audit vs `FORCE RLS`**:
   - `FORCE ROW LEVEL SECURITY` tetap berlaku bagi owner tabel/fungsi. `audit_trigger_func()` dimiliki `ygg_audit_writer` (`BYPASSRLS`) agar `INSERT` audit tidak ditolak diam-diam.
6. **Policy `core.tenants` Tanpa Rekursi**:
   - `core.is_tenant_member(p_tenant_id uuid) RETURNS boolean` — `SECURITY DEFINER STABLE`, `SET search_path = pg_catalog, core`, membaca `tenant_memberships` berdasarkan `app.user_id`.
7. **Trigger Hierarki `core.org_units_maintain_path()`** (`BEFORE INSERT OR UPDATE OF parent_id, code`):
   - Membangun `path = parent.path || code`, menolak siklus (`parent.path <@ NEW.path`), memvalidasi urutan `kind` (`company` → `branch` → `division` → `department`), dan memperbarui `path` seluruh descendant saat subtree dipindahkan.
8. **Index Khusus Performa**:
   - `GIN` index pada `tenant_memberships(roles)`, `groups(roles)`, `service_accounts(roles)` (`TEXT[]`).
   - `GiST` index pada `org_units(path)` (`ltree`).
   - Partial index `outbox_events(next_attempt_at, created_at) WHERE published_at IS NULL AND status = 'pending'`.
   - Partial index `auth_tokens(expires_at) WHERE consumed_at IS NULL`.
   - Partial unique/query index `WHERE deleted_at IS NULL` pada kolom yang sering difilter `sqlc`.
9. **Semantik `created_by` & `updated_by`**:
   - Sengaja bertipe `UUID` **tanpa hard FK** ke `core.users` agar dapat menampung ID `ServiceAccount` atau `System` (sesuai Keputusan #19).

---

## 6. Retensi Data & Kepatuhan PII (UU PDP)
1. **`core.outbox_events`**: job River `outbox_purge` menghapus event `published` berumur > 7 hari; event `dead_letter` disimpan untuk investigasi hingga diproses ulang/dihapus manual.
2. **`core.sessions` & `core.auth_tokens`**: job River harian menghapus baris yang `expires_at`/`revoked_at`/`consumed_at` berumur > 30 hari.
3. **`core.audit_logs`**: retensi berbasis partisi bulanan (`DETACH/DROP PARTITION`) sesuai kebijakan `K6`.
4. **Penghapusan User (Right to Erasure)**: karena FK `RESTRICT` dan audit bersifat append-only, user **tidak** di-hard-delete. Prosedur `core.pseudonymize_user(user_id)` mengganti PII di `core.users` (email → `deleted+<id>@invalid`, `display_name`, `phone`, `avatar_url`, `description` → `NULL`/placeholder) serta meredaksi field PII user tersebut di `audit_logs.old_data/new_data`.
