# Yggdrasil Engine — Engineering Rules & Multi-Agent Protocol

Aturan ini **WAJIB** dibaca dan dipatuhi oleh seluruh human developer dan AI agent (Developer Agent, UI Agent, QC/Tester Agent, Release Agent). Pelanggaran aturan keras di bawah ini dianggap **gagal QC (`REJECTED`)**.

---

## 1. Aturan Keras Arsitektur & Database

1. **Dilarang Akses DB di Luar `TxManager`**
   - Setiap query bisnis, mutasi Outbox, dan enqueue Job wajib berjalan di dalam `TxManager.WithinTx(ctx, opts, fn)`.
   - `TxManager` wajib mengeksekusi `SET LOCAL app.tenant_id`, `SET LOCAL app.branch_id`, `SET LOCAL app.user_id`, `SET LOCAL app.principal_type`, dan `SET LOCAL app.trace_id` di awal transaksi.
   - Koneksi pool wajib bersih saat kembali ke pool (tidak boleh ada `SET` level sesi yang bocor).
2. **Pemisahan Identitas Global vs Tenant**
   - `core.users` dan kredensial login berada di luar RLS.
   - Seluruh tabel domain aplikasi dan `core.tenant_memberships` wajib memiliki `tenant_id UUID NOT NULL` dan dilindungi PostgreSQL RLS (`ENABLE ROW LEVEL SECURITY` + `FORCE ROW LEVEL SECURITY`).
3. **Standar Kolom Tabel Domain**
   - Wajib memiliki: `id UUID PRIMARY KEY` (UUIDv7), `tenant_id UUID NOT NULL`, `version BIGINT NOT NULL DEFAULT 1`, `created_at TIMESTAMPTZ NOT NULL`, `updated_at TIMESTAMPTZ NOT NULL`, `deleted_at TIMESTAMPTZ NULL`.
   - Seluruh timestamp wajib disimpan sebagai `TIMESTAMPTZ` dalam UTC.
   - Nilai uang/presisi wajib memakai `NUMERIC`, dilarang `FLOAT`/`DOUBLE PRECISION`.
4. **Isolasi Schema & Larangan Cross-Module JOIN**
   - Setiap modul memiliki schema PostgreSQL sendiri (mis. `helpdesk.*`, `core.*`).
   - Dilarang `JOIN` atau `FOREIGN KEY` lintas schema modul (kecuali referensi ke entitas `core` seperti `tenant_id` atau `user_id` jika diizinkan kontrak).
   - Penghapusan entitas yang direferensikan modul lain wajib melalui `ReferenceRegistry` dan memakai Soft Delete (`deleted_at`).
5. **Migrasi Zero-Downtime (Expand/Contract)**
   - Dilarang migrasi destruktif langsung (`DROP COLUMN`, `RENAME COLUMN`, `ALTER TYPE` breaking) dalam satu rilis.
   - Perubahan skema wajib kompatibel mundur dengan binary versi sebelumnya yang sedang berjalan selama proses graceful handover.

---

## 2. Aturan Kontrak API, Protobuf & Keamanan

1. **Protobuf sebagai Single Source of Truth**
   - Semua endpoint publik didefinisikan di `.proto` dan dilayani via ConnectRPC.
   - Perubahan `.proto` wajib **additive-only** dan harus lolos `buf lint` serta `buf breaking`.
2. **Otorisasi Eksplisit (Cedar)**
   - Setiap RPC handler wajib memanggil Cedar enforcement sebelum mengakses data (kecuali endpoint publik eksplisit seperti `Login`, `Healthz`).
   - Menyembunyikan menu di `ShellService/GetManifest` **bukan** pengganti otorisasi RPC.
   - Kebijakan Cedar wajib mendukung 3 tipe principal: `User`, `ServiceAccount`, dan `System`.
3. **Kontrak Error Terstandar**
   - Seluruh error RPC wajib dikembalikan memakai tipe error baku Kernel:
     - `code` (kode error mesin, mis. `VALIDATION_FAILED`, `PERMISSION_DENIED`, `CONFLICT_STALE_VERSION`, `REFERENCE_IN_USE`)
     - `i18n_key` (kunci terjemahan, mis. `errors.validation.required`)
     - `params` (map parameter interpolasi)
     - `field_errors[]` (`field`, `code`, `i18n_key`, `params`)
     - `trace_id`
     - `retryable` (boolean)
4. **Secret & PII**
   - Dilarang menyimpan plaintext secret atau credential di config biasa atau log. Gunakan Secret Vault (envelope encryption).
   - Dilarang mencetak token, password, atau field PII ke `slog` structured logs.

---

## 3. Aturan Frontend (SvelteKit & Yggdrasil UI Kit)

1. **Svelte 5 Runes Only**
   - Wajib memakai Svelte 5 runes (`$state`, `$derived`, `$effect`, `$props`).
   - **Dilarang** memakai `<svelte:component>` (deprecated di Svelte 5). Gunakan variabel komponen dinamis langsung (`{@const Comp = ...} <Comp />`).
2. **Design Tokens & Tailwind v4**
   - Dilarang hardcode nilai warna hex/rgb di komponen UI. Gunakan CSS variable tokens dari UI Kit agar white-label theme per tenant tetap berfungsi.
   - Komponen aksesibel wajib dibangun di atas primitive **Bits UI**.
3. **Tipis di Native Shell (Tauri / Rust)**
   - Dilarang menaruh logika bisnis, validasi domain, atau koneksi database langsung di kode Rust Tauri.
   - Seluruh mutasi dan query dari UI (Web maupun Desktop) wajib melewati ConnectRPC client ter-generate.
4. **Tampilan Versi Otomatis**
   - App Shell wajib merender versi aplikasi di **pojok kanan bawah** dari sumber tunggal (`GetManifest.app_version` dengan fallback `VITE_APP_VERSION` yang di-inject saat build dari file `VERSION`). Dilarang menulis string versi secara hardcode di file `.svelte`.

---

## 4. Aturan Kualitas & Testing

1. **Integration Test Nyata (Tanpa Mock DB untuk Kernel)**
   - Fitur Kernel yang menyentuh DB wajib diuji terhadap PostgreSQL nyata (via Testing Kit / service container) untuk memverifikasi:
     - Isolasi RLS (Tenant A tidak bisa membaca/mengubah data Tenant B).
     - Audit trigger mencatat `user_id`, `tenant_id`, dan `trace_id`.
     - Optimistic locking (`version` mismatch mengembalikan `CONFLICT_STALE_VERSION`).
2. **Golden-Test Decimal Lintas Bahasa**
   - Setiap operasi aritmetika dan pembulatan Decimal di Go dan TypeScript wajib lulus terhadap file golden-test JSON yang sama.
3. **Lint & Format Wajib Lulus**
   - Go: `golangci-lint run`, `go test -race ./...`
   - Proto: `buf lint`, `buf breaking`
   - Frontend: `pnpm check` (`svelte-check`), `pnpm lint`, `pnpm test`

---

## 5. Protokol Multi-Agent: Development → QC → Release

Alur kerja antar-agent wajib mengikuti 3 tahap berurutan berikut agar versi, kualitas, dan tampilan UI tetap sinkron:

```mermaid
flowchart LR
  D["1. Developer Agent: Kode + Unit/Int Test + Worklog di docs/releases/pending/"] --> Q{"2. QC/Tester Agent: Validasi -> tulis docs/qc/<task>.txt"}
  Q -->|"STATUS: REJECTED"| D
  Q -->|"STATUS: APPROVED"| R["3. Release Agent: Bump VERSION + CHANGELOG + Tag vX.Y.Z[-alpha|-beta] -> Auto Update Pojok Kanan Bawah UI"]
```

### Aturan Peran Agent
1. **Developer Agent**
   - Dilarang mengubah file `VERSION` atau membuat Git tag release secara langsung.
   - Setelah selesai menulis kode, wajib membuat/memperbarui worklog di `docs/releases/pending/<YYYYMMDD>-<slug>.md` berisi:
     - Ringkasan perubahan teknis & daftar file yang diubah/ditambah.
     - Rekomendasi jenis bump: `major` | `minor` | `patch` (beserta alasannya).
     - Daftar test yang sudah dijalankan dan hasilnya.
2. **QC / Tester Agent**
   - Menguji ulang kode secara independen terhadap PRD terkait, `02_ENGINEERING_RULES.md`, dan edge cases.
   - Wajib menulis laporan ke `docs/qc/<task-or-version>.txt` dengan header baku:
     - `STATUS: APPROVED` atau `STATUS: REJECTED`
     - `TARGET_TASK:` / `DATE:` / `TEST_RESULTS:`
     - Jika `REJECTED`: daftar bug/celah bernomor, tingkat keparahan (`BLOCKER | MAJOR | MINOR`), file/baris terkait, dan langkah reproduksi.
3. **Release Agent**
   - Hanya boleh dijalankan jika file `docs/qc/<task-or-version>.txt` terakhir berstatus `STATUS: APPROVED`.
   - Meng-update file `VERSION` di root repo sesuai aturan SemVer (`MAJOR.MINOR.PATCH[-alpha|-beta]`), memindahkan isi `docs/releases/pending/*` ke `CHANGELOG.md`, dan membuat tag `v<VERSION>` sehingga CI GitHub Actions mem-build release dan memperbarui teks versi di pojok kanan bawah UI secara otomatis.
