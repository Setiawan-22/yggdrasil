# Yggdrasil Engine — Master Plan

Dokumen ini mengatur urutan pengembangan Yggdrasil Engine dari validasi risiko teknis hingga rilis komersial v1.0 dan Tooling Platform.

---

## Peta Fase

```mermaid
flowchart TD
  S["v0.0 Spike (Validasi 4 Risiko)"] --> A["v0.1 Walking Skeleton + App Helpdesk"]
  A --> B["v0.2 Operasional + Admin Console v1"]
  B --> C["v0.3 Ekstensibilitas + Admin Console v2"]
  C --> H["v0.4 Hardening / RC"]
  H --> D["v1.0 API Kernel & UI Kit Stabil"]
  D --> E["Platform: Offline, Tauri/Capacitor, Device Bridge, OTA + App POS"]
```

---

## Rincian Tiap Fase & Kriteria Selesai

### 1. v0.0 — Spike (Validasi Risiko Inti)
- **Tujuan:** Menguji 4 asumsi paling berisiko sebelum menulis kode produksi.
- **Ruang lingkup:**
  1. Graceful Handover & Zero-Downtime process replacement di Go (plus fallback strategi Windows vs Linux).
  2. Postgres RLS (`SET LOCAL`) + `pgx`/`sqlc` + `TxManager` + Audit Trigger.
  3. Benchmark & ergonomis `cedar-go` (RBAC + ABAC + `User`/`ServiceAccount`/`System`).
  4. Codegen Protobuf (custom UI options) → ConnectRPC + `DynamicForm` Svelte 5.
- **Kriteria selesai:** Keempat prototipe berjalan dan lulus uji beban/isolasi, atau arsitektur direvisi jika ada hambatan fatal.

### 2. v0.1 — Walking Skeleton
- **Tujuan:** Fondasi end-to-end paling tipis yang menembus seluruh lapisan (DB → Kernel → Protobuf/ConnectRPC → UI Kit SvelteKit), divalidasi oleh aplikasi referensi pertama (**Helpdesk / Ticketing**).
- **Kernel:**
  - `#1` Orchestration & Registry (compile-time module registration)
  - `#2` IAM (User global + `tenant_memberships`, session/JWT, Cedar RBAC/ABAC, Audit Trigger)
  - `#3` Pub/Sub (Transactional Outbox + `LISTEN/NOTIFY`)
  - `#4` Data & Storage (schema per modul, migrasi, local storage driver)
  - `#5` Jobs & Scheduler (River/Postgres queue transaksional)
  - `#6` Observability (`slog` JSON, OpenTelemetry trace ID, `/healthz`, `/readyz`, `/metrics`)
  - `#10` Timezone UTC, i18n dasar, golden-test Decimal
  - `#22` & `#26` Hierarki Tenant/Company/Branch + RLS
  - `#28` Soft Delete & Reference Registry
  - `K2` Query DSL (filter, sort, cursor pagination) · `K3` Migrasi expand/contract · `K7` Security baseline · Kontrak Error Terstandar · `TxManager` · Idempotent Seeder · `SequenceService`
- **Tooling:**
  - CLI `ygg` (`new`, `module new`, `gen`, `dev` lokal dengan Docker Postgres + Mailpit, `build` 1 binary)
  - UI Kit v1 (Design Tokens dari `design/mockup/Ui.figcraft`, Bits UI, App Shell, `DynamicForm`, `DynamicGrid`, `T6` data layer offline-ready)
  - `T2` Testing Kit dasar (ephemeral Postgres, fixture tenant/user, assert RLS & audit)
- **Kriteria selesai:** Aplikasi referensi **Helpdesk** multi-tenant berjalan penuh, dibangun **hanya** memakai API publik engine.

### 3. v0.2 — Operasional & Kolaborasi
- **Kernel:** `#7` Workflow & State Machine (guard Cedar + approval) · `#8` Notification Gateway (Email/Webhook/FCM/WA driver) · `#11` Dynamic Config & Secret Vault (envelope encryption) · `#12` Resiliency (circuit breaker, rate limit, load shedding) · `K1` Realtime Channel (WS/SSE) · `K4` HA multi-instance (leader election + cache invalidation) · `K9` Impersonation & manajemen sesi.
- **Tooling:** `T1` **Admin Console v1** (manajemen user, role/policy Cedar, feature flag, audit log viewer, monitor job).
- **Kriteria selesai:** Helpdesk memiliki approval tiket berjenjang, notifikasi real-time, dan berjalan aman di 2+ instance.

### 4. v0.3 — Ekstensibilitas & Tenant SaaS
- **Kernel:** `#9` Document, Report & Barcode Generator (`ReportDefinition` WYSIWYG JSON + `ReportDriver` **Typst** PDF, Excel/CSV + SDK `kernel/barcode` `RenderSVG`/`RenderPNG` untuk 1D `Code 128`/`EAN-13`/`EAN-8`/`Code 39` & 2D `QR Code`/`DataMatrix` di atas `QueryDSL`, `Jobs`, & `StorageDriver`) · `#14` Webhooks & API Key (`ServiceAccount`) · `#15` Custom Fields (JSONB + auto-render di `DynamicForm`) · `#16` Bulk Import/Export · `K5` Tenant Lifecycle (provision, suspend, export, purge) · `K8` Usage Metering & Kuota · `K11` Collaboration (komentar, lampiran, activity feed) · `K12` Translatable Fields · `K13` Pemrosesan file (thumbnail, AV scan, signed URL).
- **Tooling:** Admin Console v2 (**2-Pane WYSIWYG Report Designer** ala Word + `$` variable autocomplete + blok `QR / Barcode` + Live Paper Preview, custom field builder, workflow viewer, webhook manager, tenant manager) + komponen `<YggBarcode />` (proto widget `qrcode`/`barcode_code128`) + aksi Export/Print Report terintegrasi di `DynamicGrid`.
- **Kriteria selesai:** Admin tenant bisa mendesain template PDF WYSIWYG (dengan `$` data merge & blok Barcode/QR), menambah custom field, mengatur webhook, mengekspor/mencetak report (PDF/Excel/QR), dan melakukan bulk import tanpa menyentuh kode Go/Svelte.

### 5. v0.4 — Hardening & Release Candidate
- **Kernel:** `K6` Privasi & UU PDP (enkripsi PII, retensi, crypto-shredding) · `K10` Jalur modul gRPC out-of-process · **Backup & Restore Runner** (`pg_dump`/`pg_restore`, retensi, & checksum ke `StorageDriver` di atas `River` Scheduler dengan hak akses `core.admin.backup.manage`).
- **Tooling:** `T3` Paket deployment (Docker, Helm, systemd, panduan backup/DR) + **UI Backup & Restore Scheduler di Admin Console** (backup manual, jadwal otomatis, daftar arsip, & restore terverifikasi) + CLI `ygg db backup` / `ygg db restore` · `T4` Supply chain (signed release, SBOM, vuln scan) · `T5` Docs site + panduan migrasi & semver · Audit keamanan + Strix Pentest lokal + Load test.
- **Kriteria selesai:** Developer eksternal bisa membangun aplikasi dari nol hanya dengan membaca dokumentasi.

### 6. v1.0 — Stable Release
- Pembekuan API publik Kernel, Protobuf contracts, dan UI Kit dengan jaminan Semantic Versioning.

### 7. Platform Phase (Pasca-v1.0)
- `#18` Offline-First & Command Sync Engine (IndexedDB)
- `#24` Universal Client Pipeline (**Tauri** Desktop + **Capacitor** Mobile)
- `#17` Hardware & Local Device Bridge (daemon **Rust** untuk printer thermal, cash drawer, RFID)
- `#23` Module Package Manager & OTA Updates (di atas `K10` + `remote` Web Component)
- **Validasi:** Aplikasi referensi ke-2 (**POS / Retail**) berjalan offline dan terhubung ke printer thermal.
