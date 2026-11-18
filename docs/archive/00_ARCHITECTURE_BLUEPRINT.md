# Yggdrasil Engine — Architecture Blueprint (Locked)

Dokumen ini adalah **Single Source of Truth** arsitektur Yggdrasil Engine. Seluruh keputusan di bawah ini telah dikunci bersama pemilik produk dan **tidak boleh diubah** tanpa Architecture Decision Record (ADR) baru.

---

## 1. Visi & Posisi Produk
- **Tujuan**: Engine aplikasi umum (*general-purpose*), **code-first** (bukan low-code seperti Frappe/Odoo), agar developer aplikasi cukup fokus pada logika bisnis inti tanpa membangun ulang infrastruktur dasar.
- **Target**: Dipakai internal maupun dikomersialkan untuk developer eksternal.
- **Model Bisnis & Lisensi (Open-Core)**:
  - **Kernel + SDK + UI Kit dasar**: **Apache-2.0** (dibuka Public pada `v1.0`; selama `v0.0`–`v0.3` repository bersifat **Private**).
  - **Tooling Platform** (#17 Device Bridge, #23 Marketplace/OTA, #24 Native Wrappers) & dukungan enterprise: **Lisensi Komersial**, diverifikasi secara offline melalui file lisensi bertanda tangan **Ed25519** (tetap jalan di lingkungan *on-premise* tanpa internet).
- **Batasan Scope Tegas (Hanya Kernel + Tooling)**:
  - Tidak ada lapis "Modul Resmi" di dalam engine.
  - Fitur domain-spesifik (#9 Document/Report, #13 Global Search, #19 Ledger, #20 Booking, #21 Rules/Pricing, #27 Tax/Multi-Currency) **keluar dari scope engine** dan menjadi tanggung jawab aplikasi. Kernel tetap menyediakan *driver interface* (storage, notification, dll.) agar aplikasi dapat menempelkan ekstensi tanpa memodifikasi engine.

---

## 2. Stack Teknologi Terkunci

| Lapisan | Teknologi | Catatan |
|---|---|---|
| **Backend / Kernel** | **Go** | Modular monolith, 1 binary produksi (`go:embed` UI) |
| **Database** | **PostgreSQL** | Satu-satunya dependensi wajib di profil minimal |
| **Akses Data** | **`pgx` + `sqlc`** | Type-safe SQL codegen; invariant ditegakkan DB |
| **Kontrak & API** | **Protobuf + `buf` + ConnectRPC** | Single source of truth: Go handler, TS client, JSON HTTP, OpenAPI, `protovalidate`, UI metadata |
| **Otorisasi (Authz)** | **Cedar (`cedar-go`)** | Embedded RBAC + ABAC; mendukung principal `User`, `ServiceAccount`, `System` |
| **Job Queue & Cron** | **Antrean berbasis Postgres (River / `SKIP LOCKED`)** | Enqueue transaksional + leader election via advisory lock |
| **Frontend / App Shell** | **SvelteKit (mode SPA/Static)** | Svelte 5 (Runes), di-embed ke binary Go; juga dibungkus Tauri/Capacitor |
| **Design System** | **Tailwind CSS v4 + CSS Vars + Bits UI** | Komponen bergaya shadcn-svelte (kode dimiliki penuh), token white-label per tenant |
| **Decimal** | Go: `shopspring/decimal` / `apd` · TS: `decimal.js` | Diseragamkan lewat **golden-test JSON bersama** di CI |
| **Rust** | **Hanya** #17 Device Bridge daemon & Tauri Desktop Shell | Nol logika bisnis di Rust |
| **Mobile** | **Capacitor** | Membungkus SvelteKit SPA yang sama |

---

## 3. Arsitektur Sistem

```mermaid
flowchart TD
  subgraph Client["Tooling: Yggdrasil UI Kit"]
    Shell["App Shell SvelteKit SPA (Web/PWA · Tauri · Capacitor)"]
    DS["Design System + DynamicForm / DynamicGrid / DynamicDetail"]
  end

  subgraph Binary["Satu Binary Go: Yggdrasil Kernel (Modular Monolith)"]
    API["ConnectRPC Gateway + Authn + Trace + Error Contract"]
    Kernel["Kernel: Registry, TxManager, IAM/Cedar, Event Bus, Jobs, Workflow, Notification, Webhooks, Custom Fields, Bulk IO, Config/Vault, Resiliency"]
    AppMod["Modul Bisnis Aplikasi (In-Process, Compile-Time)"]
  end

  ExtMod["Modul Pihak Ketiga / OTA (Out-of-Process via gRPC)"]
  Bridge["#17 Device Bridge (Rust Daemon Lokal)"]
  PG[("PostgreSQL: Schema per Modul · RLS · Audit Trigger · Outbox · Job Queue")]

  Shell -->|"ConnectRPC (HTTPS / WSS)"| API
  API --> Kernel --> AppMod
  Kernel <-->|"gRPC"| ExtMod
  Shell <-->|"Localhost WS/HTTP"| Bridge
  AppMod -->|"TxManager (pgx + sqlc)"| PG
  Kernel -->|"TxManager (pgx + sqlc)"| PG
```

---

## 4. Ringkasan 21 Keputusan Arsitektur Terkunci

1. **Model Modul Hybrid**: Modul aplikasi di-compile ke binary Go (performa penuh, transaksi DB bersama). *Zero-downtime* dicapai via **graceful handover** proses (socket inheritance + rolling/blue-green). Modul pihak ketiga/OTA berjalan out-of-process via **gRPC**.
2. **Modular Monolith, Batteries-Included**: Profil minimal cukup **1 binary Go + PostgreSQL** (queue, pub/sub `LISTEN/NOTIFY` + outbox, cache, cron). Setiap subsistem punya *driver interface* untuk upgrade ke Redis/NATS/S3.
3. **Multi-Tenancy & Isolasi Modul**: 1 PostgreSQL schema per modul; setiap tabel domain memiliki `tenant_id` (dan opsional `branch_id`) yang ditegakkan **PostgreSQL RLS** lewat `SET LOCAL`. Hierarki tenant → company → branch memakai `ltree`/closure table. Tenant besar dapat diarahkan ke dedicated DB lewat tenant router.
4. **Invariant Ditegakkan Database**: RLS, Audit Trail Trigger (membaca `app.user_id`, `app.trace_id`, `app.tenant_id`), dan Soft Delete di-generate oleh tooling migrasi sehingga tidak bisa di-bypass oleh bug kode atau modul gRPC.
5. **Kontrak Antar-Modul Ketat**: Komunikasi antar-modul hanya lewat **API Protobuf** dan event **Transactional Outbox** (*at-least-once* + idempotency key). Dilarang JOIN/FK lintas schema modul (kecuali ke entitas core). **Reference Registry** memblokir hard delete jika entitas masih direferensikan modul lain.
6. **Single-Source-of-Truth API**: `.proto` menghasilkan Go server, TS client, HTTP/JSON, OpenAPI, validasi `protovalidate`, dan metadata UI untuk `DynamicForm`/`DynamicGrid`.
7. **IAM Built-In + Cedar**: Authn built-in (opaque session web, JWT berumur pendek + refresh token mobile/API, MFA/TOTP, passkey, adapter OIDC/SAML). Authz memakai **Cedar** (RBAC + ABAC) yang dapat diedit live dari Admin Console dan dipakai sebagai *guard* Workflow.
8. **Fondasi Offline-First**: Seluruh primary key memakai **UUIDv7** (bisa dibuat di client) + kolom `version` (*optimistic locking*). Sinkronisasi bersifat *server-authoritative* (antrean command IndexedDB divalidasi ulang server).
9. **Developer Experience (Library + CLI `ygg`)**: Engine diimpor sebagai library Go (`go get`), dipandu CLI `ygg` (`new`, `module new`, `gen`, `dev`, `migrate`, `build`).
10. **Kompatibilitas Versi**: Protobuf bersifat **additive-only** (`buf breaking` di CI). Client mengirim `X-Ygg-Client-Version` + capability header; manifest memiliki `min_client_version`; force update dikendalikan lewat Dynamic Config.
11. **Jobs & Workflow Transaksional**: Enqueue job dan publish event terjadi di dalam transaksi DB yang sama dengan mutasi bisnis. Workflow berupa state machine deklaratif + approval berjenjang dengan guard Cedar.
12. **Decimal Lintas Bahasa**: Tanpa Rust/WASM; memakai native Go & TS dengan golden-test JSON bersama.
13. **Subsistem Kernel Lengkap**: Notification (#8), Webhooks & API Key (#14), Custom Fields JSONB (#15), dan Bulk Import/Export (#16) berada di Kernel di atas Jobs + Outbox.
14. **Desktop vs Web & API Container**: 100% logika bisnis berada di Go Binary. UI SvelteKit SPA identik untuk Web & Desktop (Tauri). Tauri hanya shell tipis + Device Bridge, memanggil Go Binary via ConnectRPC (remote container atau local sidecar). Development v0.1 dimulai dari Web/SPA.
15. **Identitas Global vs Keanggotaan Tenant**: Tabel `users` berada di luar RLS (1 akun bisa bergabung ke banyak tenant/cabang); relasi akses disimpan di `tenant_memberships` yang diproteksi RLS.
16. **`TxManager` (Unit of Work)**: Seluruh akses DB, Outbox, dan Jobs wajib melewati `TxManager` Kernel yang menyetel `SET LOCAL` di awal transaksi dan membersihkannya sebelum koneksi kembali ke pool.
17. **Kontrak Error Terstandar**: Seluruh error ConnectRPC memakai struktur baku (`code`, `i18n_key`, `params`, `field_errors[]`, `trace_id`, `retryable`) sehingga `DynamicForm` otomatis menyorot field bermasalah.
18. **Idempotent Seeder**: Seeder berbasis versi/checksum untuk mengisi data bawaan saat boot aplikasi dan saat provisioning tenant baru.
19. **Tipe Principal Cedar**: Membedakan `User`, `ServiceAccount`, dan `System` sejak v0.1.
20. **`SequenceService` per Tenant**: Generator nomor dokumen atomik per tenant/cabang/periode agar nomor urut tidak bocor atau bentrok.
21. **Orkestrasi Lokal `ygg dev`**: Satu perintah menyalakan Postgres, Mailpit, hot-reload Go, dan Vite HMR SvelteKit.

---

## 5. Standarisasi UI ("Schema-First Hybrid")

UI dipisahkan antara **Kontrak (Kernel)** dan **Implementasi (Tooling — Yggdrasil UI Kit)**:
- **3 Mode Render Manifest** (`core.v1.ShellService/GetManifest`):
  1. `schema` (~85% layar CRUD standar & modul gRPC): dirender otomatis oleh `DynamicForm`, `DynamicGrid`, `DynamicDetail` dari metadata Protobuf + definisi Custom Fields.
  2. `builtin` (~15% layar kompleks): komponen `.svelte` kustom yang di-register saat `ygg build` (lazy-loaded). Jika komponen tidak ada di bundle versi client, otomatis *fallback* ke mode `schema`.
  3. `remote` (Platform / #23): Web Component (ES Module + Shadow DOM) bertanda tangan Ed25519 yang hanya berkomunikasi lewat SDK bridge shell.
- **Widget Registry per Field**: Developer dapat menukar renderer satu field spesifik (mis. peta koordinat, signature pad) tanpa menulis ulang satu halaman penuh.
- **Svelte 5 Runes**: Wajib memakai sintaks komponen dinamis Svelte 5 (dilarang `<svelte:component>` yang sudah deprecated).
- **Versi di UI**: App Shell otomatis menampilkan versi dari file `VERSION` (melalui `GetManifest` + fallback build-time) di **pojok kanan bawah** layar.
