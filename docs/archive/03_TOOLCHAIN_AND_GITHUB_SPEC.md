# Yggdrasil Engine — Toolchain & Professional GitHub Specification

Dokumen ini menetapkan standar tools lokal, governance repository GitHub, aturan versioning, dan pipeline GitHub Actions profesional untuk Yggdrasil Engine.

---

## 1. Status Visibilitas & Lisensi Repository
- **Fase Awal (`v0.0` – `v0.3`)**: Repository GitHub bersifat **Private**.
- **Fase Rilis Publik (`v1.0.0+`)**: Repository dibuka menjadi **Public** dengan lisensi **Apache-2.0** untuk Kernel, SDK, CLI `ygg`, dan UI Kit dasar (ditambah `NOTICE` untuk komponen komersial/Platform terpisah).

---

## 2. Daftar Toolchain Wajib (Local & CI)

| Tool | Versi Target | Fungsi |
|---|---|---|
| **Go** | `1.24.x` (min `1.24`) | Runtime & compiler Kernel + CLI `ygg` |
| **PostgreSQL** | `17.x` (min `16`) | Database utama (RLS, `ltree`, `SKIP LOCKED`, JSONB) |
| **Node.js & pnpm** | Node `22 LTS` · pnpm `10.x` | Build SvelteKit SPA, UI Kit, TS client codegen |
| **Buf CLI (`buf`)** | `1.50+` | Lint Protobuf, deteksi breaking change, codegen Go & TS |
| **sqlc** | `1.28+` | Codegen query SQL type-safe untuk `pgx` |
| **Goose** (atau **Atlas**) | Terbaru stabil | Manajemen file migrasi SQL expand/contract |
| **golangci-lint** | `1.64+` | Linter statis Go |
| **Task** (`go-task`) / Make | `3.x` | Task runner standar (`task dev`, `task test`, `task gen`) |
| **Docker / Mailpit** | Terbaru | Postgres lokal & fake SMTP untuk `ygg dev` |
| **GoReleaser** | `2.x` | Cross-compile & packaging release multi-OS/arch di CI |
| **Syft** & **Cosign** | Terbaru | Generate SBOM (SPDX/CycloneDX) & artifact signing (OIDC) |
| **Trivy**, **gosec**, **govulncheck** | Terbaru | Pemindaian kerentanan kode, dependensi, dan container |
| **Rust + Tauri CLI** *(Fase Platform)* | Rust stable · Tauri `v2` | Device Bridge (#17) & Desktop Shell (#24) |

---

## 3. Standar Governance Repository GitHub

Struktur file tata kelola yang wajib ada di root repository:

```text
.github/
├── CODEOWNERS
├── dependabot.yml
├── PULL_REQUEST_TEMPLATE.md
├── ISSUE_TEMPLATE/
│   ├── bug_report.yml
│   ├── feature_request.yml
│   └── adr_proposal.yml
└── workflows/
    ├── ci.yml
    ├── security.yml
    └── release.yml
LICENSE          # Apache-2.0 (disiapkan sejak awal)
SECURITY.md      # Kebijakan pelaporan kerentanan
CONTRIBUTING.md  # Panduan kontribusi & konvensi commit
VERSION          # Single source of truth versi aktif (mis. 0.1.0-alpha)
CHANGELOG.md     # Catatan rilis terstruktur
```

### Aturan Branching & Commit
- **Model**: Trunk-based development.
  - Branch `main` **selalu** dalam kondisi dapat di-build dan lulus semua CI check.
  - Branch kerja berumur pendek dengan prefiks: `feat/`, `fix/`, `spike/`, `docs/`, `chore/`, `ci/`, `release/`.
- **Branch Protection Ruleset pada `main`**:
  - Wajib melalui Pull Request (dilarang direct push ke `main`, termasuk admin jika memungkinkan).
  - Wajib lulus semua status check `ci.yml` dan `security.yml`.
  - Wajib *Squash Merge* atau *Rebase Merge* (riwayat linear), dilarang *force push*.
- **Conventional Commits**:
  - Format: `<type>(<scope>): <deskripsi singkat>`
  - Type yang diizinkan: `feat`, `fix`, `docs`, `refactor`, `test`, `chore`, `ci`, `perf`, `build`.
  - Breaking change ditandai dengan `!` (mis. `feat(proto)!: ...`) atau footer `BREAKING CHANGE:`.

---

## 4. Aturan Semantic Versioning & Otomatisasi UI

### Format Versi
`MAJOR.MINOR.PATCH[-PRERELEASE]` (tag Git diawali huruf `v`, misal `v0.1.0-alpha`).

| Bagian | Kapan Naik | Contoh |
|---|---|---|
| **MAJOR** | Breaking change kontrak publik Kernel / Protobuf / UI Kit (berlaku mulai `v1.0.0` ke atas) | `1.0.0` → `2.0.0` |
| **MINOR** | Penambahan fitur/modul Kernel baru yang backward-compatible (atau perubahan milestone selama `v0.x`) | `0.1.0-alpha` → `0.2.0-alpha` |
| **PATCH** | Bug fix, perbaikan temuan QC, atau security patch tanpa fitur/API baru | `0.1.0-alpha` → `0.1.1-alpha` |
| **Suffix** | `-alpha` (dev aktif `v0.1`–`v0.3`), `-beta` (stabilisasi `v0.4`), `-rc.N` (kandidat rilis), *(kosong)* untuk stable release | `0.4.0-beta` → `1.0.0` |

### Mekanisme Auto-Update Teks Versi di Pojok Kanan Bawah UI
1. File **`VERSION`** di root repo berisi versi aktif tanpa prefiks `v` (contoh: `0.1.0-alpha`).
2. Saat `ygg build` atau `release.yml` berjalan:
   - Go binary menerima nilai lewat `-ldflags "-X github.com/yggdrasil/core/version.Current=$(cat VERSION)"`.
   - SvelteKit build menerima `VITE_APP_VERSION=$(cat VERSION)`.
   - Saat runtime, `ShellService/GetManifest` juga mengembalikan `app_version` dari Go binary agar versi UI dan server selalu sinkron.
3. Komponen footer/corner di App Shell SvelteKit menampilkan `v{app_version}` di **pojok kanan bawah**.

---

## 5. Spesifikasi GitHub Actions Workflows

### A. `ci.yml` (Trigger: `pull_request` ke `main`, `push` ke `main`)
1. **Job `proto-and-codegen`**:
   - Jalankan `buf lint`.
   - Jalankan `buf breaking --against '.git#branch=main'` (pada PR).
   - Jalankan `buf generate` & `sqlc generate`, lalu cek `git diff --exit-code` (memastikan developer tidak lupa commit hasil codegen).
2. **Job `go-test`** *(dengan `services: postgres:17`)*:
   - `golangci-lint run`
   - `go test -race -cover ./...` (termasuk integration test RLS & Audit Trigger).
3. **Job `ui-and-golden-test`**:
   - `pnpm install --frozen-lockfile`
   - `pnpm check` (`svelte-check`) & `pnpm lint`
   - Jalankan **Golden Decimal Test** di Go dan TypeScript terhadap file test JSON bersama.
   - `pnpm build` (verifikasi static SPA output siap di-`go:embed`).

### B. `security.yml` (Trigger: `pull_request` ke `main`, `schedule` mingguan)
> [!NOTE]
> Karena repository bersifat **Private** pada `v0.0`–`v0.3`, workflow ini memakai scanner open-source yang berjalan penuh di runner standar tanpa memerlukan lisensi GitHub Advanced Security. CodeQL ditambahkan saat transisi ke **Public** pada `v1.0`.
1. `govulncheck ./...` (kerentanan dependensi Go).
2. `gosec ./...` (SAST kode Go).
3. `pnpm audit --audit-level=high` (dependensi frontend).
4. `trivy fs --scanners vuln,secret .` (pemindaian secret bocor & CVE).
5. `dependabot.yml`: pembaruan otomatis mingguan untuk `gomod`, `npm`, dan `github-actions`.

### C. `release.yml` (Trigger: `push` tag `v*.*.*`)
1. **Validasi Gate**: Memverifikasi tag cocok dengan isi file `VERSION` dan memastikan tag berasal dari commit di `main` yang telah lulus CI & memiliki catatan QC `APPROVED`.
2. **Build & Package (`GoReleaser`)**:
   - Build SvelteKit SPA (dengan `VITE_APP_VERSION`).
   - Build binary Go (`ygg` CLI & reference server) dengan `-ldflags` menyertakan `VERSION`, commit SHA, dan timestamp, untuk target `linux/amd64`, `linux/arm64`, `windows/amd64`, `darwin/arm64`.
3. **Supply Chain Security**:
   - Generate **SBOM** untuk setiap artefak menggunakan `syft`.
   - Generate `checksums.txt` dan tanda tangani menggunakan **`cosign`** (keyless OIDC saat tersedia, atau key-based secret jika dibatasi environment private).
4. **Publish**: Membuat GitHub Release otomatis berisi artefak, SBOM, signature, dan potongan `CHANGELOG.md` versi terkait (menandai `prerelease: true` jika tag mengandung `-alpha`/`-beta`/`-rc`).
