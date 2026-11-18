## Ringkasan Perubahan
<!-- Jelaskan perubahan teknis, modul yang disentuh, dan alasannya -->

## Jenis Perubahan
- [ ] `feat` (fitur baru)
- [ ] `fix` (perbaikan bug)
- [ ] `docs` / `chore` / `refactor` / `ci`

## Checklist Kepatuhan (`docs/rules/ENGINEERING_RULES.md`)
- [ ] **Database & `TxManager`:** Semua query bisnis berjalan lewat `TxManager.WithinTx` dengan `SET LOCAL` (tidak ada akses `*pgxpool.Pool` langsung).
- [ ] **Multi-Tenancy & RLS:** Tabel domain memiliki `tenant_id`, `ENABLE` + `FORCE ROW LEVEL SECURITY`, `UUIDv7`, `version`, `deleted_at`, dan UTC `TIMESTAMPTZ`.
- [ ] **Otorisasi Cedar:** Setiap endpoint RPC memanggil Cedar enforcement (bukan hanya filter UI manifest).
- [ ] **Protobuf Additive-Only:** Perubahan `.proto` lolos `buf lint`, `buf format`, dan `buf breaking`.
- [ ] **Frontend (Svelte 5):** Memakai runes (`$state`, `$derived`, `$effect`, `$props`), tanpa `<svelte:component>`, dan memakai CSS variable tokens (`--ygg-*`).
- [ ] **Antislop:** Tidak ada abstraksi/interface prematur (1 implementasi), dead code, atau komentar basa-basi.
- [ ] **Testing:** Lulus `go test -race ./...` di Linux (CI) dan tidak ada secret/PII di log maupun commit.
