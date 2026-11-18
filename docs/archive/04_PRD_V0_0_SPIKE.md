# Yggdrasil Engine — PRD v0.0 Spike (Architecture Risk Validation)

## 1. Tujuan
Membuktikan kelayakan teknis **4 risiko arsitektur paling kritis** sebelum membangun kode produksi Kernel & UI Kit. Seluruh eksperimen ditulis di direktori terisolasi `spikes/` dan dapat dibuang/direfaktor setelah menghasilkan laporan verifikasi.

---

## 2. Daftar Eksperimen & Kriteria Kelulusan (Pass/Fail)

### Spike 1 — Graceful Handover (Zero-Downtime Binary Restart)
- **Hipotesis**: Binary Go dapat melakukan restart ke versi baru dengan mewariskan listener socket sehingga koneksi HTTP aktif tidak terputus (*zero dropped requests*).
- **Skenario Uji**:
  1. Jalankan server HTTP v1 yang melayani endpoint lambat (simulasi 500ms) dan endpoint cepat.
  2. Kirim beban konstan (mis. 50 req/detik) menggunakan load generator (`hey` / `vegeta` / Go test client).
  3. Picu handover ke binary v2 saat request sedang berjalan.
- **Kriteria Lulus**:
  - `0` failed/dropped requests selama transisi.
  - Request baru setelah handover dilayani oleh binary v2 (dibuktikan lewat response header versi).
  - Binary v1 keluar bersih (*exit code 0*) setelah seluruh request in-flight selesai.
- **Catatan OS**: Uji di Linux (native `SO_REUSEPORT` / FD passing) dan dokumentasikan perilaku/limitasi fallback di Windows untuk development lokal.

---

### Spike 2 — `TxManager` + PostgreSQL RLS + `sqlc` + Audit Trigger
- **Hipotesis**: Pola `TxManager.WithinTx` dengan `pgxpool` + `sqlc` + `SET LOCAL` aman terhadap kebocoran sesi antar-tenant di connection pool dan otomatis merekam audit trail.
- **Skenario Uji**:
  1. Siapkan 2 schema (`core`, `spike_tickets`) dengan tabel `tickets` (`id` UUIDv7, `tenant_id`, `version`, `deleted_at`) yang dilindungi `ENABLE` + `FORCE ROW LEVEL SECURITY`.
  2. Pasang PostgreSQL trigger `audit_log_trigger` yang membaca `current_setting('app.user_id', true)` dan `current_setting('app.trace_id', true)`.
  3. Jalankan 100 goroutine paralel dengan `pgxpool` terbatas (mis. max 5 koneksi) yang secara acak melakukan `INSERT`, `SELECT`, `UPDATE` untuk Tenant A dan Tenant B.
- **Kriteria Lulus**:
  - `0` kebocoran data lintas tenant (Tenant A tidak pernah melihat/mengubah baris Tenant B).
  - Query tanpa melalui `TxManager` (tanpa `app.tenant_id`) ditolak / mengembalikan 0 baris oleh RLS.
  - `100%` mutasi `INSERT`/`UPDATE` tercatat di tabel audit dengan `user_id`, `tenant_id`, dan `trace_id` yang tepat.
  - Tidak ada error *connection state leak* saat koneksi dipakai ulang oleh tenant berbeda.

---

### Spike 3 — Benchmark `cedar-go` (RBAC + ABAC Latency)
- **Hipotesis**: Evaluasi kebijakan Cedar (`cedar-go`) cukup cepat untuk dijalankan pada setiap RPC tanpa menjadi bottleneck.
- **Skenario Uji**:
  1. Muat 1.000 kebijakan Cedar campuran (RBAC + ABAC kondisi atribut seperti `resource.branch_id == principal.branch_id && resource.amount < 50000000`) untuk `User`, `ServiceAccount`, dan `System`.
  2. Jalankan Go benchmark (`go test -bench`) mensimulasikan evaluasi paralel per request.
- **Kriteria Lulus**:
  - Latensi **p99 < 1 ms** per evaluasi (in-memory policy set).
  - Strategi reload kebijakan live (atomic pointer swap / `sync.RWMutex`) terbukti bebas data race (`go test -race`).

---

### Spike 4 — Codegen Protobuf Custom Options → `DynamicForm` (Svelte 5)
- **Hipotesis**: Satu definisi `.proto` dengan custom field options (label, widget, placeholder, required, group, order) dapat di-parse untuk menghasilkan JSON UI Schema yang langsung dirender oleh komponen `DynamicForm` Svelte 5 tanpa `<svelte:component>`.
- **Skenario Uji**:
  1. Buat `ticket.proto` sederhana dengan custom options (`ygg.ui.v1.field`).
  2. Buat generator Go ringan (atau `protoc` plugin) yang membaca `FileDescriptorProto` dan menghasilkan `ticket.ui.json`.
  3. Buat komponen minimal `DynamicForm.svelte` (Svelte 5 runes, Tailwind v4) yang merender form dari `ticket.ui.json` + menampilkan error per field sesuai Error Contract.
- **Kriteria Lulus**:
  - Field `string`, `enum`, `bool`, `int/decimal`, dan `timestamp` ter-render otomatis dengan label dan urutan sesuai `.proto`.
  - Validasi/Error Contract simulasi menyorot field spesifik di UI.
  - Nol pemakaian `<svelte:component>`.

---

## 3. Deliverable Akhir v0.0 Spike
1. Kode prototipe di `spikes/01-handover`, `spikes/02-rls-txmanager`, `spikes/03-cedar-bench`, `spikes/04-proto-ui`.
2. Laporan hasil uji & rekomendasi penyesuaian (jika ada) di `docs/releases/pending/v0.0-spike.md`.
3. Lolos verifikasi QC Agent dengan laporan `docs/qc/v0_0_spike.txt` berstatus `STATUS: APPROVED`.
