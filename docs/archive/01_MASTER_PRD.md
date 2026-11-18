# Yggdrasil Engine — Master Product Requirements Document (PRD)

Dokumen ini mendefinisikan spesifikasi fungsional, kontrak antar-lapisan, dan kriteria penerimaan (*Definition of Done*) untuk **Yggdrasil Engine** dari fase `v0.0 Spike` hingga `v1.0` dan `Platform`.

---

## 1. Ringkasan Eksekutif, Persona & Non-Goals

### 1.1 Masalah yang Diselesaikan
Setiap kali membangun aplikasi bisnis baru (SaaS, internal tools, manajemen operasional), developer menghabiskan 60–70% waktu untuk membangun ulang fondasi yang sama: autentikasi, multi-tenancy, audit trail, job queue, notifikasi, workflow approval, ekspor/impor, dan UI CRUD. Yggdrasil menyediakan fondasi tersebut sebagai **Kernel Go + Yggdrasil UI Kit (SvelteKit) + CLI `ygg`** yang terstandarisasi dan siap produksi.

### 1.2 Target Persona
1. **Engine Core Maintainer**: Membangun & menjaga Kernel, CLI, dan UI Kit.
2. **Application Developer** *(pengguna utama produk)*: Mengimpor Yggdrasil sebagai library Go + UI Kit untuk membangun aplikasi bisnis (*code-first*) dalam hitungan hari.
3. **Tenant Admin**: Mengonfigurasi user, role/kebijakan Cedar, feature flags, custom fields, workflow threshold, webhook, dan tema white-label langsung dari Admin Console.
4. **End User**: Menggunakan aplikasi melalui Web/PWA, Desktop (Tauri), atau Mobile (Capacitor).

### 1.3 Non-Goals (Dikeluarkan Secara Sengaja)
- **Bukan Low-Code / No-Code**: Developer tetap menulis kode Go & Protobuf (opsional `.svelte` untuk layar kompleks).
- **Bukan Engine ERP**: Fitur domain spesifik — **Document/Report Generator (#9)**, **Global Search (#13)**, **Ledger (#19)**, **Booking (#20)**, **Rules/Pricing (#21)**, **Tax & Multi-Currency (#27)** — **tidak ada di dalam engine** dan dibuat di level aplikasi menggunakan *driver interface* yang disediakan Kernel.
- **Tidak Ada Lapis Modul Resmi**: Engine hanya terdiri dari **Kernel** dan **Tooling**.

---

## 2. Spesifikasi Fungsional — Lapis KERNEL (Go + PostgreSQL)

### 2.1 Fondasi Inti (`v0.1`)
| ID | Subsistem | Spesifikasi & Invariant |
|---|---|---|
| **#1** | **Core Orchestration & Module Registry** | Pendaftaran modul in-process (compile-time) dan out-of-process (gRPC di `v0.4`). Manajemen lifecycle `Init → Start → Ready → Drain → Stop`. Zero-downtime update via **graceful handover** socket. |
| **#2** | **Security, IAM & Audit Trail** | Authn built-in: opaque session (web), short-lived JWT + refresh token (API/mobile), MFA/TOTP, passkey, adapter OIDC/SAML. Authz: **Cedar** embedded (RBAC + ABAC) untuk principal `User`, `ServiceAccount`, `System`. Pemisahan tabel `core.users` (global, non-RLS) dan `core.tenant_memberships` (RLS). Audit trail otomatis via PostgreSQL trigger membaca `app.user_id`, `app.tenant_id`, `app.trace_id`. |
| **#3** | **Event-Driven Pub/Sub** | Bus internal berbasis **Transactional Outbox** + `PostgreSQL LISTEN/NOTIFY` (driver swappable ke NATS/Redis). Pengiriman *at-least-once* dengan wajib `idempotency_key` di consumer. |
| **#4** | **Data & Storage Abstraction** | `TxManager` (Unit of Work) mengikat transaksi `pgx`/`sqlc` dengan `SET LOCAL`. 1 schema PostgreSQL per modul. Abstraksi File Storage (`LocalFS` default, swappable ke `S3`/`MinIO`). |
| **#5** | **Background Jobs & Scheduler** | Antrean berbasis PostgreSQL (`SKIP LOCKED`, River/sejenisnya) dengan enqueue transaksional, retry + exponential backoff, dead-letter queue, dan cron terdistribusi (leader election via advisory lock). |
| **#6** | **Observability & Telemetry** | OpenTelemetry traces & metrics, `slog` JSON terstruktur (redaksi PII/secret), propagasi `trace_id` ke DB/Outbox/Jobs/Error. Endpoint `/healthz`, `/readyz`, `/metrics`. |
| **#10** | **Localization, Timezone & Precision Math** | Penyimpanan waktu wajib UTC (`TIMESTAMPTZ`), konversi zona waktu per tenant/user, ICU MessageFormat bersama (Go + TS), `numeric` + Decimal (`shopspring/decimal` & `decimal.js` terverifikasi golden-test). |
| **#22** | **Hierarchical Data Foundation** | Struktur `Tenant → Company → Branch / OrgUnit` memakai PostgreSQL `ltree` / closure table untuk pewarisan izin dan isolasi cabang. |
| **#26** | **Implicit Multi-Tenancy & Branch Isolation** | PostgreSQL RLS (`ENABLE` + `FORCE`) pada semua tabel domain menggunakan `SET LOCAL app.tenant_id` dan `app.branch_id`. Tenant router mendukung pemisahan ke dedicated DB untuk tenant besar. |
| **#28** | **Cross-Module Data Integrity** | Soft delete (`deleted_at`) seragam + Trash Bin. **Reference Registry** melacak ketergantungan lintas schema dan memblokir hard delete jika entitas masih direferensikan (`REFERENCE_IN_USE`). |
| **K2** | **Query DSL Standar** | Kontrak filter (`eq`, `neq`, `in`, `gte`, `lte`, `contains`), multi-column sort, dan **cursor-based pagination** yang di-translate aman ke SQL terparameterisasi untuk memberi makan `DynamicGrid`. |
| **K3** | **Zero-Downtime Migrations** | Runner migrasi terpusat per schema modul mengikuti pola *expand/contract* agar kompatibel selama graceful handover. |
| **K7** | **Security Baseline** | Proteksi CSRF, CORS policy per tenant, security headers, rate limiting per tenant/API key, dan header `Idempotency-Key` pada RPC mutasi. |
| **FND** | **Kontrak Error, Seeder & Sequence** | Error Contract baku (`code`, `i18n_key`, `params`, `field_errors[]`, `trace_id`, `retryable`); Idempotent Seeder (app boot & tenant provision); `SequenceService` atomik per tenant/cabang/periode. |

### 2.2 Operasional & Resiliensi (`v0.2`)
| ID | Subsistem | Spesifikasi & Invariant |
|---|---|---|
| **#7** | **Workflow & State Machine** | State machine deklaratif per entitas (state, transisi, guard memakai kebijakan Cedar, aksi memicu event/job) + pola approval berjenjang. Threshold & approver dapat diubah live. |
| **#8** | **Unified Notification Gateway** | Pengiriman terpadu via driver SMTP (Email), FCM/APNs (Push), Webhook, dan WhatsApp Cloud API. Template per tenant + i18n, preferensi user, dan log pengiriman dengan retry di atas Jobs. |
| **#11** | **Dynamic Config & Secret Vault** | Konfigurasi bisnis & Feature Flags yang dapat diubah live (dengan cache invalidation lintas instance). Secret Vault memakai *envelope encryption* (DEK per tenant, master key dari env/KMS); secret tidak pernah dikirim kembali ke UI. |
| **#12** | **Resiliency & Graceful Lifecycle** | Urutan shutdown: stop accept → drain HTTP → drain running jobs → flush outbox → close DB pool. Circuit breaker + timeout + retry budget untuk panggilan eksternal, plus load shedding saat overload. |
| **K1** | **Realtime Channel** | Server-Sent Events (SSE) / WebSocket terautentikasi untuk notifikasi in-app, progres bulk job, dan pembaruan live `DynamicGrid`. |
| **K4** | **HA Multi-Instance** | Leader election untuk cron/scheduler dan mekanisme pub/sub invalidasi cache & config antar-instance binary. |
| **K9** | **Impersonation & Session Management** | Admin berwenang dapat *impersonate* user untuk debugging dengan jejak audit eksplisit (`actor_id` vs `impersonator_id`) dan daftar sesi/perangkat aktif yang dapat dicabut (*revoke*). |

### 2.3 Ekstensibilitas & Data Operations (`v0.3`)
| ID | Subsistem | Spesifikasi & Invariant |
|---|---|---|
| **#14** | **Webhooks & 3rd-Party API Gateway** | Outbound webhook dengan HMAC signature, retry exponential, dan delivery log; Inbound API gateway berbasis Scoped API Key (`ServiceAccount`) + OpenAPI ter-generate. |
| **#15** | **Custom Fields & Dynamic Schema** | Penambahan field dinamis per entitas berbasis JSONB (tervalidasi tipe/regex), definisi disimpan di DB dan otomatis digabungkan ke metadata UI `DynamicForm`/`DynamicGrid`. |
| **#16** | **Bulk Import/Export Pipeline** | Pipeline asinkron CSV/XLSX berbasis Jobs dengan validasi baris-per-baris, laporan baris gagal (downloadable error CSV), dan laporan progres realtime via K1. |
| **K5** | **Tenant Lifecycle** | API & job untuk *provisioning* tenant baru (jalankan seeder), *suspend/unsuspend*, *export full tenant data*, dan *hard purge*. |
| **K8** | **Usage Metering & Quota** | Penghitungan metrik pemakaian per tenant (storage, API calls, active users, job runs) dan penegakan kuota. |
| **K11** | **Collaboration Primitives** | Komentar, lampiran, dan *activity feed* generik yang dapat ditempelkan ke entitas mana pun berdasarkan `(entity_type, entity_id)`. |
| **K12** | **Translatable Fields** | Dukungan penyimpanan & fallback terjemahan konten data per locale pada field yang ditandai translatable. |
| **K13** | **File Processing Pipeline** | Hook pemrosesan file asinkron (pembuatan thumbnail gambar, pemindaian antivirus via driver ClamAV/eksternal, dan signed URL). |

### 2.4 Hardening & Out-of-Process (`v0.4`)
| ID | Subsistem | Spesifikasi & Invariant |
|---|---|---|
| **K6** | **Privasi Data & UU PDP** | Enkripsi field PII tingkat aplikasi, kebijakan retensi otomatis, dan mekanisme **crypto-shredding** untuk memenuhi hak penghapusan tanpa merusak integritas log audit. |
| **K10** | **Jalur Modul Out-of-Process (gRPC)** | Host & SDK bagi modul pihak ketiga yang berjalan di proses terpisah dengan koneksi gRPC terautentikasi (`System` principal) dan isolasi crash. |

---

## 3. Spesifikasi Fungsional — Lapis TOOLING

### 3.1 Yggdrasil UI Kit (SvelteKit SPA + Design System)
- **App Shell**: Layout responsif (collapsible sidebar, topbar, breadcrumb, command palette/quick nav, notification drawer, user/tenant/branch switcher, footer pojok kanan bawah menampilkan `v{app_version}` otomatis).
- **Design System**: Tailwind CSS v4 + CSS variable tokens (mendukung mode Light/Dark dan tema *white-label* per tenant) + Bits UI + komponen milik sendiri bergaya shadcn-svelte (Button, Input, Select, Dialog, Drawer, Toast, Badge, Tabs, Card, DataTable).
- **Schema-Driven Engine (#25)**:
  - `ShellService/GetManifest`: Mengembalikan menu, route, dashboard widgets, entity tabs, dan schema UI yang **sudah disaring Cedar**.
  - `DynamicGrid`: Tabel dengan Query DSL filter builder, kolom dari Protobuf + Custom Fields, sorting, cursor pagination, bulk action, dan export trigger.
  - `DynamicForm`: Form otomatis dari metadata Protobuf + Custom Fields, validasi client/server, auto-highlight `field_errors[]` dari Error Contract, dukungan **Widget Registry per field**.
  - `DynamicDetail`: Tampilan detail entitas dengan workflow status/approval bar, entity tabs, dan collaboration chatter (K11).
- **Data Layer Offline-Ready (T6)**: Cache ETag untuk manifest/schema di IndexedDB dan abstraksi command client agar migrasi ke #18 di fase Platform tidak mematahkan API UI Kit.

### 3.2 Admin Console (`T1`)
UI bawaan Engine (memakai UI Kit yang sama) yang hanya muncul untuk principal berwenang:
- **v0.2 (Admin Console v1)**: Manajemen User & Tenant Membership, Cedar Policy Editor & Simulator, Audit Trail Viewer, Feature Flags & Dynamic Config, Job Queue Monitor.
- **v0.3 (Admin Console v2)**: Custom Field Builder, Workflow Definition Viewer/Threshold Editor, Outbound Webhook & API Key Manager, Tenant Lifecycle & Quota Dashboard.

### 3.3 CLI `ygg` & Testing Kit (`T2`)
- **CLI `ygg`**:
  - `ygg new <app>` — scaffold proyek aplikasi baru.
  - `ygg module new <name>` — scaffold modul domain (proto, sqlc queries, migrations, Go service).
  - `ygg gen` — jalankan `buf generate`, `sqlc generate`, dan component registry UI.
  - `ygg dev` — orkestrasi Postgres + Mailpit + Go hot-reload + Vite HMR.
  - `ygg migrate` — jalankan migrasi expand/contract.
  - `ygg build` — compile SvelteKit SPA (inject `VERSION`), embed via `go:embed`, build 1 binary produksi.
- **Testing Kit (`T2`)**: Ephemeral PostgreSQL test harness, factory fixture `Tenant`/`Branch`/`User`, `FakeClock`, `FakeNotifier`, serta helper `AssertRLSIsolated` dan `AssertAuditRecorded`.

### 3.4 Packaging, Docs & Platform Tooling
- **T3 (Deployment)**: Official Dockerfile multi-stage, Helm chart, systemd unit file, panduan Backup/Restore & DR.
- **T4 (Supply Chain)**: GoReleaser, Syft SBOM, Cosign artifact signing, Dependabot, Trivy/gosec/govulncheck.
- **T5 (Docs)**: Situs dokumentasi, quickstart "< 15 menit", kebijakan SemVer & deprecation.
- **Platform (Pasca-v1.0)**:
  - **#18 Offline & Sync Engine**: Antrean command IndexedDB dengan UUIDv7 + *server-authoritative* reconciliation (`pending` → `confirmed`/`rejected`).
  - **#24 Universal Client Pipeline**: Pembungkus Tauri v2 (Desktop) & Capacitor (Android/iOS) untuk SvelteKit SPA yang sama.
  - **#17 Hardware & Local Device Bridge (Rust)**: Daemon lokal untuk printer thermal ESC/POS, cash drawer, timbangan/RFID via localhost WebSocket/HTTP atau Tauri IPC.
  - **#23 Module Package Manager & OTA**: Distribusi modul gRPC + `remote` Web Component bertanda tangan Ed25519 tanpa downtime.

---

## 4. Aplikasi Referensi (Dogfooding Contract)
Engine wajib dibuktikan melalui dua aplikasi yang dibangun **hanya menggunakan API publik Kernel + UI Kit** (tidak boleh mengakses internal package Engine):
1. **Referensi 1 (`v0.1`–`v0.3`) — Multi-Tenant Helpdesk**: Menguji Tenant/Branch, RBAC/ABAC Cedar, Audit Trail, `SequenceService` (`TKT-YYYY-NNNN`), Workflow approval eskalasi, Notifikasi email/WA, Custom Fields pada tiket, Bulk Import kontak, dan Admin Console.
2. **Referensi 2 (`Platform`) — POS / Retail**: Menguji Offline-First (#18), Tauri Desktop (#24), dan Rust Device Bridge (#17) untuk cetak struk thermal.

---

## 5. Matriks Milestone & Definition of Done

| Fase | Versi Target | Kriteria Selesai (DoD) |
|---|---|---|
| **v0.0 Spike** | `0.0.1-alpha` | 4 eksperimen risiko (graceful handover, RLS+sqlc+audit, benchmark Cedar, Protobuf→DynamicForm) lulus ambang batas kelayakan. |
| **v0.1 Walking Skeleton** | `0.1.0-alpha` | Kernel fondasi + CLI `ygg` + UI Kit dasar berjalan; App Helpdesk CRUD multi-tenant, ter-audit, dan terproteksi Cedar lulus end-to-end test. |
| **v0.2 Operasional** | `0.2.0-alpha` | Workflow, Notification, Config/Vault, Resiliency, Realtime, HA, Impersonation, dan Admin Console v1 aktif; Helpdesk berjalan di 2 instance paralel. |
| **v0.3 Ekstensibilitas** | `0.3.0-alpha` | Webhooks/API Key, Custom Fields, Bulk IO, Tenant Lifecycle, Metering, Collaboration, dan Admin Console v2 aktif; admin dapat menambah field tanpa ubah kode. |
| **v0.4 Hardening** | `0.4.0-beta` | UU PDP, modul gRPC out-of-process, Docker/Helm, docs site, load test & security audit selesai; siap transisi ke publik. |
| **v1.0 Stable** | `1.0.0` | Repo dibuka **Public (Apache-2.0)**; API publik Kernel & UI Kit dibekukan dengan jaminan SemVer. |
| **Platform** | `1.1.0+` | Tooling #18, #24, #17, #23 rilis dan terbukti lewat aplikasi referensi kedua (POS). |
