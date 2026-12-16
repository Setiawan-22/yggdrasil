# Yggdrasil — Engineering Rules & Guardrails

Aturan ini **WAJIB** dipatuhi oleh seluruh agent koding, reviewer agent, dan developer yang menulis kode di repositori Yggdrasil.

---

## 0. Batas Modifikasi Inti Engine vs Modul Bisnis (CRITICAL)
1. **Dilarang menyentuh inti engine saat mengembangkan modul bisnis:** ketika membangun aplikasi/modul bisnis, agent maupun developer **hanya boleh** bekerja di direktori modul bisnis/aplikasi dan memanggil API publik `kernel/` serta `ui/`. Area inti engine (`kernel/`, `migrations/core/`, `sql/queries/core/`, `kernel/db/`, `proto/ygg/`, `gen/`, `cmd/ygg/`, dan komponen inti `ui/src/lib/` / `ui/src/routes/admin/`) bersifat **read-only** bagi pengembang modul.
2. **Dilarang membuat tambalan internal (*local patch/fork/workaround*) untuk bug engine:** jika ditemukan bug atau keterbatasan pada engine saat membangun modul bisnis, **jangan** akali atau tambal di dalam modul bisnis — **laporkan dan perbaiki langsung di sisi inti engine** melalui PR khusus engine agar seluruh aplikasi tetap konsisten dan aman saat upgrade.

---

## 1. Aturan Database, `TxManager`, & Multi-Tenancy (CRITICAL)
1. **Dilarang menjalankan query DB bisnis di luar `TxManager`.** Semua repository `sqlc` harus menerima `pgx.Tx` (atau interface `DBTX` dari `TxManager`), bukan `*pgxpool.Pool` langsung.
2. **`TxManager` wajib menyetel session context di awal setiap transaksi:**
   ```sql
   SELECT set_config('app.tenant_id', $1, true);
   SELECT set_config('app.user_id', $2, true);
   SELECT set_config('app.trace_id', $3, true);
   SELECT set_config('app.principal_type', $4, true);
   ```
   Parameter `true` (`is_local = true`) wajib digunakan agar setting otomatis hilang saat transaksi berakhir dan tidak bocor ke koneksi pool berikutnya.
3. **Tabel `users` berada di luar RLS** (identitas global). Seluruh tabel bisnis dan `tenant_memberships` **wajib** memiliki kolom `tenant_id UUID NOT NULL` dan mengaktifkan `ENABLE ROW LEVEL SECURITY` + `FORCE ROW LEVEL SECURITY`.
4. **Dilarang `JOIN` atau `FOREIGN KEY` lintas schema modul**, kecuali ke entitas core (`core.tenants`, `core.users`, `core.files`). Relasi antar-modul menggunakan UUID + `Reference Registry` untuk proteksi hapus.
5. **Semua Primary Key entitas menggunakan `UUIDv7`**, disertai kolom `version BIGINT NOT NULL DEFAULT 1` dan `deleted_at TIMESTAMPTZ` (soft delete).
6. **Semua waktu disimpan sebagai `TIMESTAMPTZ` (UTC).**
7. **Migrasi skema wajib mengikuti pola expand/contract** agar kompatibel dengan graceful handover (tidak boleh langsung `DROP COLUMN` atau `RENAME COLUMN` yang dipakai binary aktif).

---

## 2. Aturan Go & Kontrak Antar-Modul
1. **Satu transaksi = satu unit konsistensi:** perubahan data bisnis, insert ke `outbox_events`, dan enqueue `river_jobs` harus berada di transaksi `TxManager` yang sama.
2. **Jangan pernah menelan atau menyembunyikan error.** Bungkus error dengan konteks (`fmt.Errorf("...: %w", err)`) atau kembalikan error terstandar Yggdrasil (`yggerr.Error`).
3. **Kontrak Error Terstandar wajib dipakai untuk semua endpoint ConnectRPC:**
   - Setiap error API harus membawa `code`, `i18n_key`, `params`, `field_errors[]` (`field`, `code`, `i18n_key`), dan `trace_id`.
   - Dilarang mengembalikan string error mentah database/internal ke client.
4. **Otorisasi (Cedar):** setiap handler RPC wajib melakukan pengecekan policy Cedar secara eksplisit di server (penyaringan manifest UI bukan pengamanan).
5. **Logging:** gunakan `log/slog` terstruktur (JSON) dengan menyertakan `trace_id`, `tenant_id`, dan `user_id` dari `context.Context`.

---

## 3. Aturan Protobuf & API
1. **Single Source of Truth:** seluruh API publik dan metadata UI didefinisikan di `.proto`.
2. **Additive-Only:** perubahan `.proto` tidak boleh merusak kompatibilitas mundur (`buf breaking` wajib lulus). Tidak boleh mengubah nomor tag field atau tipe field yang sudah ada.
3. **Validasi** didefinisikan di `.proto` menggunakan `buf.validate` (`protovalidate`).
4. **Metadata UI** (`label`, `i18n_key`, `widget`, `order`, `group`, `hidden`, `readonly`) ditulis sebagai custom Protobuf options agar `DynamicForm` dan `DynamicGrid` ter-generate otomatis.

---

## 4. Aturan Frontend (Svelte 5 + UI Kit)
1. **Svelte 5 Runes Only:** gunakan `$state`, `$derived`, `$effect`, `$props`. **Dilarang** memakai sintaks Svelte 4 (`export let`, `$:`, `createEventDispatcher`) atau `<svelte:component>` yang sudah deprecated.
2. **Semua komunikasi ke backend wajib lewat client ConnectRPC yang ter-generate.** Dilarang `fetch()` manual ke endpoint bisnis.
3. **Styling:** gunakan Tailwind CSS v4 + design tokens CSS variables (`--ygg-*`). Dilarang hardcode warna hex/rgb di komponen UI Kit agar white-label per tenant tetap berfungsi.
4. **Komponen aksesibel:** bangun di atas primitive **Bits UI**.
5. **Fallback aman:** jika manifest menyebut komponen `builtin` yang tidak ada di registry client, tampilkan fallback `schema` atau placeholder informatif — jangan pernah crash.
6. **Konsistensi Desain & Mockup (WAJIB):** Seluruh halaman aplikasi/modul bisnis harus seragam mengikuti tata letak referensi `examples/helpdesk/`, mockup `design/mockup/Ui.figcraft`, dan token `design/mockup/tokens.md`. Gunakan komponen UI Kit yang sudah tersedia (`DynamicForm`, `DynamicGrid`, `DynamicDetail`, `Autocomplete`, `Card`, `Dialog`, `Toast`, `WorkflowDiagram`, `CollaborationPanel`, `YggBarcode`) — cukup ubah schema, data, dan teks domain tanpa merombak estetika visual engine.

---

## 5. Aturan Antislop (Kualitas & Kebersihan Kode)
1. **Jangan membuat abstraksi atau wrapper prematur.** Jangan membuat interface hanya untuk 1 implementasi kecuali itu memang *driver interface* resmi di blueprint (Storage, Notifier, Search, Cache).
2. **Jangan mengulang logika (DRY secara wajar).** Ekstrak helper hanya jika logika muncul berulang dan identik secara semantik.
3. **Komentar hanya menjelaskan *MENGAPA* (non-obvious), bukan *APA*.** Hapus komentar basa-basi seperti `// loop through items` atau `// return result`.
4. **Jaga fungsi tetap kecil, dangkal, dan memakai early return.**
5. **Jangan menulis kode spekulatif ("untuk nanti")** di luar scope PRD fase yang sedang dikerjakan.
6. **Tidak ada file sampah atau dead code.** Hapus import, variabel, fungsi, dan file contoh yang tidak terpakai sebelum selesai.

---

## 6. Checklist Audit Keamanan Khusus Yggdrasil (Untuk Reviewer)
- [ ] Tidak ada query bisnis yang memakai `*pgxpool.Pool` langsung tanpa `TxManager`.
- [ ] Setiap tabel baru punya `tenant_id`, `ENABLE/FORCE ROW LEVEL SECURITY`, `version`, `deleted_at`, dan audit trigger.
- [ ] Tes RLS membuktikan Tenant A **tidak pernah** bisa membaca/mengubah data Tenant B (termasuk lewat SQL langsung dengan `SET LOCAL`).
- [ ] Setiap RPC mengecek otorisasi Cedar (termasuk membedakan `User` vs `ServiceAccount` vs `System`).
- [ ] Error yang dikembalikan ke client tidak membocorkan detail SQL, stack trace, atau data tenant lain.
- [ ] Secret/credential tidak pernah muncul di log `slog` maupun respons API.
