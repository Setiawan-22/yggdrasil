# Quickstart — Membangun Aplikasi dengan Yggdrasil Engine

Panduan cepat (<15 menit) untuk membuat aplikasi bisnis multi-tenant baru di atas **Yggdrasil Engine**.

---

## 1. Prasyarat
- **Go 1.27+**, **Node.js 22+ & pnpm 12+**, **Docker** (PostgreSQL 17 + Mailpit), **sqlc**, dan **buf**.

## 2. Jalankan Infrastruktur Lokal & Aplikasi Referensi
```bash
# 1. Jalankan PostgreSQL 17 & Mailpit
docker compose up -d

# 2. Terapkan migrasi SQL & jalankan server Helpdesk + Vite UI
go run ./cmd/ygg dev
```
Buka `http://127.0.0.1:8080` (atau `http://127.0.0.1:5173` saat HMR).

## 3. Membuat Aplikasi & Modul Baru
```bash
# Scaffold aplikasi baru
ygg new my-erp

# Tambah modul domain baru di dalam aplikasi
cd my-erp
ygg module new inventory

# Generate Protobuf, sqlc, dan UI component registry
ygg gen
```

## 4. Aturan Wajib Pengembang Modul
1. **Jangan Sentuh Inti Engine:** Fokus hanya pada modul bisnis Anda (`modules/...` atau app sendiri). **Dilarang** mengubah `kernel/`, `migrations/core/`, `proto/ygg/`, `cmd/ygg/`, atau komponen inti `ui/`. Jika menemukan bug di engine, jangan ditambal di modul — perbaiki langsung di inti engine.
2. **Mode Single-Tenant vs Multi-Tenant:** Jika aplikasi hanya memiliki 1 tenant, set `SingleTenant: true` di `app.Config` — UI otomatis menyembunyikan field *Organization slug* di `/login`, Tenant Switcher di topbar, dan menu `/admin/tenants`.
3. **Database:** Semua query bisnis lewat `TxManager` (`WithinTx` / `WithinSystemTx`), jangan pernah memanggil `*pgxpool.Pool` secara langsung.
3. **Tabel Tenant-Scoped:** Wajib memiliki `id UUIDv7`, `tenant_id`, `version`, `created_at`, `updated_at`, `deleted_at`, `ENABLE + FORCE ROW LEVEL SECURITY`, composite FK `(tenant_id, id)`, index di setiap FK, dan `core.audit_trigger_func()`.
4. **API & UI:** Gunakan `kernel/errcontract` untuk error RPC, dan gunakan client ConnectRPC hasil generate di Svelte 5 (`$state`, `$derived`, `$effect`) dengan token warna `--ygg-*`.
5. **Konsistensi Desain UI (WAJIB):** Ikuti tampilan referensi `examples/helpdesk/` & `design/mockup/Ui.figcraft` memakai komponen UI Kit bawaan — cukup ubah schema, data, dan label domain agar tampilan seluruh modul seragam.
6. **Verifikasi:** Jalankan `go vet ./...`, `go test -count=1 ./...`, `sqlc diff`, `buf lint`, `pnpm --dir ui check`, dan `pnpm --dir ui test`.

---

## 5. Fitur UI Kit & CLI Siap Pakai
- **`Autocomplete` (`$lib/components/ui`):** Pencarian sinkron (`options`) atau asinkron (`onSearch` debounced) berdasarkan kode & nama dengan *highlight* otomatis. Set `allowCreate={true}` + `onCreateNew={(query) => ...}` untuk menampilkan opsi & dialog konfirmasi *"Item tidak ditemukan — tambah item baru?"*.
- **`DynamicForm` Draft Auto-Save:** Aktif otomatis (`autoSaveDraft = true`, atau kustom `draftKey`) menyimpan draf form ke IndexedDB dan menampilkan banner *"Ada draf lokal yang belum tersimpan — Lanjutkan Draf / Buang"* saat halaman dibuka kembali.
- **Universal Command Palette (`Ctrl+K` / `Cmd+K`):** Aktif otomatis di App Shell untuk lompat ke modul/Admin Console, pindah cabang, dan aksi cepat (mendukung prefix `>`).
- **Diagnostik Sistem (`ygg doctor`):** Jalankan `go run ./cmd/ygg doctor` (opsi `--dsn`, `--json`, `--skip-db`) untuk mengecek toolchain, `YGG_VAULT_MASTER_KEY`, koneksi PostgreSQL, ekstensi (`ltree`, `pg_trgm`), `FORCE ROW LEVEL SECURITY`, dan audit trigger pada seluruh tabel ber-`tenant_id`.
