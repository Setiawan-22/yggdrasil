# Contributing to Yggdrasil Engine

Terima kasih telah berkontribusi di **Yggdrasil Engine**. Seluruh kontributor dan AI agent wajib mematuhi [docs/rules/ENGINEERING_RULES.md](docs/rules/ENGINEERING_RULES.md).

## 1. Alur Branching (PR-Only ke `main`)
- Branch `main` harus selalu dalam kondisi buildable dan lulus seluruh CI check.
- **Dilarang** push langsung ke `main`; semua perubahan wajib melalui Pull Request (Squash/Rebase merge).
- Gunakan prefiks branch yang jelas:
  - `feat/<nama-fitur>` — fitur baru
  - `fix/<nama-bug>` — perbaikan bug
  - `docs/<topik>` — pembaruan dokumentasi
  - `chore/<tugas>` — tooling, dependency, housekeeping
  - `ci/<workflow>` — perubahan GitHub Actions / CI

## 2. Format Commit (Conventional Commits)
Gunakan format:
```text
<type>(<scope>): <deskripsi singkat>
```
- **Type:** `feat`, `fix`, `docs`, `refactor`, `test`, `chore`, `ci`, `perf`, `build`
- **Contoh:**
  - `feat(kernel): add TxManager SET LOCAL context propagation`
  - `fix(ui-kit): prevent integer coercion error in DynamicForm`
  - `docs(adr): record Cedar PolicyIterator threshold`
- Untuk breaking change (setelah `v1.0`), tambahkan `!` setelah scope atau footer `BREAKING CHANGE:`.

## 3. Verifikasi Sebelum Membuka PR
- Go: `go vet ./...` dan `go test -race ./...` (CI menjalankan `-race` di Linux).
- Protobuf: `buf lint` dan `buf format -d --exit-code`.
- Frontend (`ui/`): `pnpm check` dan `pnpm build`.
- Pastikan tidak ada file `.env`, credential, atau file sementara yang ikut ter-commit.
