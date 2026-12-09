# Yggdrasil Engine — Architecture Blueprint

> Dokumen ini adalah sumber kebenaran arsitektur Yggdrasil Engine (hasil sesi desain & grill-me). Semua PRD, aturan engineering, dan kode harus mengacu ke sini.

---

## 1. Visi Produk
- **Produk komersial**: engine aplikasi yang **general** (tidak berfokus pada ERP) dan **code-first**. Developer tetap menulis kode (bukan low-code seperti Frappe/Odoo), namun tidak perlu membangun ulang fondasi aplikasi.
- **Scope engine = Kernel + Tooling saja.** Tidak ada lapis "modul resmi". Logika domain (keuangan, booking, pajak, dll.) sepenuhnya menjadi tanggung jawab aplikasi yang dibangun di atas engine.
- **Lisensi open-core**: Kernel + SDK berlisensi Apache-2.0. Tooling Platform tertentu (`#17` Device Bridge, `#23` Package Manager/OTA, `#24` Universal Client) dan dukungan enterprise memakai lisensi komersial (verifikasi offline via file lisensi bertanda tangan Ed25519).

---

## 2. Stack Teknologi

| Lapisan | Pilihan |
|---|---|
| Backend / Kernel | **Go** (1.23+) |
| Database | **PostgreSQL** (satu-satunya dependensi runtime wajib) |
| Frontend | **SvelteKit** mode SPA/static, di-embed via `go:embed` |
| UI Kit | Tailwind CSS v4 + design tokens (CSS vars, white-label per tenant) + **Bits UI** + komponen gaya shadcn-svelte + **TanStack Table & Virtual** (`@tanstack/table-core` + `@tanstack/virtual-core`, MIT) untuk `DynamicGrid` |
| Kontrak & API | **Protobuf** + `buf` + **ConnectRPC** (+ OpenAPI ter-generate) |
| Akses Data | **pgx + sqlc** |
| Authz | **Cedar** (`cedar-go`, embedded) |
| Job Queue | Antrean di atas Postgres (River atau sejenisnya) |
| Decimal | Go: `shopspring/decimal` / `apd` · TS: `decimal.js`, diseragamkan lewat golden-test bersama |
| Rust | **Hanya** `#17` Device Bridge daemon dan shell desktop **Tauri** |
| Mobile | **Capacitor** |

---

## 3. Pembagian Sistem (Kernel vs Tooling)

| Lapis | Sistem |
|---|---|
| **Kernel** (inti) | 1 Orchestration & Registry · 2 IAM & Audit · 3 Pub/Sub · 4 Data & Storage · 5 Jobs & Scheduler · 6 Observability · 7 Workflow & State Machine · 8 Notification Gateway · 9 Document, Report & Barcode Generator (`ReportDefinition` WYSIWYG JSON + `ReportDriver` Typst PDF, Excel/CSV + SDK `kernel/barcode` 1D/2D SVG/PNG) · 10 Locale/Timezone/Decimal · 11 Dynamic Config & Vault · 12 Resiliency · 14 Webhooks & API Key Gateway · 15 Custom Fields · 16 Bulk Import/Export · 22 Hierarki Tenant/Org · 26 Multi-Tenancy/RLS · 28 Soft Delete & Reference Registry |
| **Kernel** (tambahan fondasi) | K1 Realtime Channel (WS/SSE) · K2 Query DSL (filter, sort, cursor pagination) · K3 Migrasi zero-downtime (expand/contract) · K4 HA multi-instance · K5 Tenant Lifecycle · K6 Privasi & UU PDP · K7 Security baseline · K8 Metering & Kuota · K9 Impersonation & sesi · K10 Jalur modul gRPC out-of-process · K11 Collaboration · K12 Translatable Fields · K13 Pemrosesan file |
| **Tooling** | **UI Kit** (App Shell + Design System + `#25` Schema-Driven Form/Grid + `<YggBarcode />` widget `qrcode`/`barcode_code128` + aksi Export/Print Report dari `DynamicGrid` + **2-Pane WYSIWYG Report Designer** dengan `$` variable autocomplete di v0.3) · CLI `ygg` (termasuk `ygg db backup`/`restore`) · T1 Admin Console (termasuk **Backup & Restore Scheduler** di v0.4) · T2 Testing Kit · T3 Paket deployment · T4 Supply chain · T5 Docs site · T6 Data layer offline-ready · `#17` Device Bridge (Rust, termasuk native `ESC/POS` & `ZPL` barcode print) · `#18` Offline & Sync · `#23` Package Manager/OTA · `#24` Universal Client (Tauri + Capacitor) |
| **Di luar scope engine** | ~~13 Global Search~~ · ~~19 Ledger~~ · ~~20 Booking~~ · ~~21 Rules/Pricing~~ · ~~27 Tax/Multi-Currency~~ |

> Kernel tetap menyediakan *driver interface* (storage, notifikasi, search, dll.) agar aplikasi bisa menambah kemampuan domain tanpa memodifikasi engine.

---

## 4. Arsitektur Tingkat Tinggi

```mermaid
flowchart TD
  subgraph Client["Tooling: UI Kit (1 UI untuk Web & Desktop)"]
    Shell["App Shell SvelteKit (Web/PWA, Tauri, Capacitor)"]
    DS["Design System + DynamicForm/DynamicGrid"]
  end
  subgraph Binary["Satu Binary Go: Kernel (Modular Monolith)"]
    API["ConnectRPC Gateway + Auth + Trace"]
    Kernel["Kernel: Registry, IAM/Cedar, Event Bus, Jobs, Workflow, Notification, Webhooks, Custom Fields, Bulk IO, Config"]
    AppMod["Modul Bisnis Aplikasi (in-process, compile-time)"]
  end
  ExtMod["Modul Pihak Ketiga (proses terpisah via gRPC)"]
  Bridge["Device Bridge (Rust daemon lokal)"]
  PG[("PostgreSQL: schema per modul + RLS + audit trigger + outbox + job queue")]
  Shell --> API --> Kernel --> AppMod
  Kernel <--> ExtMod
  Shell <--> Bridge
  AppMod --> PG
  Kernel --> PG
```

---

## 5. 21 Keputusan Arsitektur yang Sudah Dikunci

1. **Model modul hybrid**: modul aplikasi di-compile ke binary Go. Zero-downtime dicapai lewat graceful handover proses (warisan socket + rolling/blue-green). Modul pihak ketiga/OTA berjalan sebagai proses gRPC terpisah.
2. **Modular monolith, batteries-included**: profil minimal cukup 1 binary + Postgres. Semua subsistem punya *driver interface* untuk ditukar ke Redis/NATS/Meilisearch/S3.
3. **Multi-tenancy**: 1 Postgres schema per modul. Setiap tabel bisnis punya `tenant_id` (& `branch_id`) yang ditegakkan **RLS** lewat `SET LOCAL`. Tenant besar bisa memakai dedicated DB via tenant router. Hierarki tenant → company → branch memakai ltree/closure table.
4. **Invariant di level database**: RLS, audit trigger (`app.user_id`/`app.trace_id`), dan soft delete di-generate oleh tooling migrasi.
5. **Kontrak antar-modul ketat**: komunikasi hanya lewat API Protobuf dan event via **Transactional Outbox** (at-least-once + idempotency key). Tidak ada JOIN/FK lintas modul (kecuali entitas core). **Reference Registry** menolak hard delete yang masih direferensikan.
6. **API single-source-of-truth**: satu file `.proto` menghasilkan handler Go, client TS, JSON HTTP, OpenAPI, validasi (`protovalidate`), dan metadata UI.
7. **IAM**: authn built-in (opaque session web, JWT berumur pendek + refresh token mobile/API, MFA, passkey, adapter SSO). Authz memakai **Cedar** (RBAC + ABAC, live-editable, dipakai juga sebagai guard Workflow).
8. **Offline-ready dari kernel**: semua ID memakai **UUIDv7** + kolom `version` (optimistic locking). Sync bersifat *server-authoritative* via antrean command IndexedDB.
9. **DX**: engine berupa library + CLI `ygg` (`new`, `module new`, codegen, `dev`, `build`).
10. **Kompatibilitas versi**: Protobuf hanya boleh berubah secara additive (`buf breaking` di CI). Client mengirim `X-Ygg-Client-Version` + capabilities; manifest mendukung `min_client_version` & force update.
11. **Jobs & Workflow**: job queue transaksional di kernel; workflow berupa state machine deklaratif + approval berjenjang dengan guard Cedar.
12. **Decimal**: library native Go & TS dengan aturan pembulatan standar, diuji dengan golden-test JSON bersama di CI.
13. **Notification, Webhooks, Custom Fields, Bulk IO**: seluruhnya di Kernel di atas Jobs + Outbox. Custom Fields disimpan sebagai JSONB dan otomatis dirender oleh `DynamicForm`.
14. **Desktop vs Web & API Container**: 100% logika bisnis di Go Binary. SvelteKit SPA yang sama dipakai untuk Web dan Desktop (Tauri). Tauri hanya shell tipis (window, tray, auto-update, `#17` Device Bridge) yang berkomunikasi via ConnectRPC (ke API Container remote atau Go sidecar lokal). Jalur development utama v0.1 dimulai dari Web/SPA, lalu dibungkus Tauri di fase Platform.
15. **Identitas Global vs Keanggotaan Tenant**: `users` berada di luar RLS (1 akun bisa masuk ke banyak tenant/cabang); relasi tenant/cabang/role disimpan di `tenant_memberships` yang diproteksi RLS.
16. **`TxManager` (Unit of Work)**: seluruh akses DB, Outbox, dan Job Queue wajib lewat `TxManager` Kernel yang menyetel `SET LOCAL app.tenant_id`, `app.user_id`, `app.trace_id` dan membersihkannya sebelum koneksi kembali ke pool.
17. **Kontrak Error Terstandar**: semua error ConnectRPC memakai skema baku (`code`, `i18n_key`, `params`, `field_errors[]`, `trace_id`) agar `DynamicForm` otomatis menyorot field dan menerjemahkan pesan.
18. **Idempotent Seeder**: seeder berbasis versi/checksum di Kernel untuk mengisi role, policy Cedar, dan workflow default saat boot maupun provisioning tenant.
19. **Tipe Principal Cedar**: sejak v0.1 membedakan `User`, `ServiceAccount`, dan `System`.
20. **`SequenceService` per Tenant**: generator nomor dokumen atomik per tenant/cabang/periode (mis. `TKT-2026-0001`).
21. **Orkestrasi Lokal `ygg dev`**: satu perintah menyalakan Postgres, Mailpit, hot-reload Go, dan Vite HMR SvelteKit.
22. **UUIDv7 sebagai satu-satunya Primary Key**: semua PK memakai `uuid` (UUIDv7, RFC 9562). ULID tidak dipakai sebagai PK. Representasi tampilan ULID base32 (konversi 1:1 dari byte yang sama) hanya dipertimbangkan pasca-v1.0 bila ada kebutuhan nyata dari konsumen data.

---

## 6. Standarisasi UI ("Schema-First Hybrid")
- **Kernel**: opsi Protobuf untuk UI, `core.v1.ShellService/GetManifest`, slot registry, penyaringan manifest oleh Cedar, dan definisi Custom Fields.
- **UI Kit (Tooling)**: design tokens (white-label), komponen dasar Bits UI + Tailwind v4, App Shell, `DynamicForm` / `DynamicGrid` / `DynamicDetail`, widget registry per field, cache manifest/skema di IndexedDB (ETag).
- **Mode render**: `schema` | `builtin` (lazy-loaded component registry dari `ygg build`, fallback ke `schema` jika tidak ditemukan) | `remote` (Web Component bertanda tangan + SDK bridge di fase Platform).
- **Svelte 5**: wajib memakai runes dan komponen dinamis langsung (dilarang memakai `<svelte:component>` yang sudah deprecated).
