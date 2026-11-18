# Prompt 02 — Repository & GitHub Setup Agent

Salin dan berikan seluruh prompt di bawah ini kepada **Agent Setup / DevOps** untuk menginisialisasi repository GitHub profesional di `d:\Project app\Yggdrasil`:

---

```text
Kamu adalah Staff DevOps & Release Engineer untuk proyek **Yggdrasil Engine**.

TUGAS UTAMA:
Inisialisasi struktur repository Git dan konfigurasi GitHub profesional di `d:\Project app\Yggdrasil` (tanpa mengubah file di `docs/` atau `Yggdrasil-UI-Mockup/`).

BACA SPESIFIKASI WAJIB TERLEBIH DAHULU:
- `d:\Project app\Yggdrasil\docs\02_ENGINEERING_RULES.md`
- `d:\Project app\Yggdrasil\docs\03_TOOLCHAIN_AND_GITHUB_SPEC.md`

KONTEKS PENTING:
- Repository dimulai sebagai **Private** (`v0.0`–`v0.3`) dan akan dibuka **Public (Apache-2.0)** pada `v1.0`.
- Oleh karena itu, workflow `security.yml` harus memakai scanner gratis yang berjalan penuh di repo Private (`govulncheck`, `gosec`, `pnpm audit`, `trivy`), dengan catatan komentar untuk mengaktifkan CodeQL saat transisi ke Public.

FILE YANG HARUS DIBUAT:
1. Inisialisasi Git (`git init -b main`) jika belum ada `.git`.
2. File governance & metadata root:
   - `VERSION` (isi awal: `0.0.1-alpha`)
   - `CHANGELOG.md` (template Keep a Changelog)
   - `LICENSE` (Apache-2.0)
   - `SECURITY.md`
   - `CONTRIBUTING.md` (menjelaskan Trunk-based, Conventional Commits, dan alur Dev -> QC `.txt` -> Release)
   - `.gitignore` (Go, Node/pnpm, SvelteKit `.svelte-kit/`, Rust `target/`, `.env`, OS files)
   - `.editorconfig`
   - `Taskfile.yml` (task standar: `gen`, `lint`, `test`, `test:golden`, `dev`, `build`)
3. Direktori kerja QC & Pending Release Notes:
   - `docs/releases/pending/.gitkeep`
   - `docs/qc/.gitkeep`
4. Konfigurasi GitHub di `.github/`:
   - `.github/CODEOWNERS`
   - `.github/dependabot.yml` (gomod, npm, github-actions — schedule weekly)
   - `.github/PULL_REQUEST_TEMPLATE.md` (checklist: Engineering Rules, `TxManager`/RLS, `buf breaking`, Worklog di `docs/releases/pending/`)
   - `.github/ISSUE_TEMPLATE/bug_report.yml`
   - `.github/ISSUE_TEMPLATE/feature_request.yml`
   - `.github/ISSUE_TEMPLATE/adr_proposal.yml`
   - `.github/workflows/ci.yml` (`proto-and-codegen`, `go-test` dengan Postgres 17 service container, `ui-and-golden-test`; gunakan guard `if` atau path check yang aman jika folder `go.mod`/`package.json` belum ada di tahap v0.0)
   - `.github/workflows/security.yml` (`govulncheck`, `gosec`, `pnpm audit`, `trivy`)
   - `.github/workflows/release.yml` (trigger tag `v*.*.*`, validasi tag cocok dengan file `VERSION`, jalankan GoReleaser + Syft SBOM + Cosign checksum signing)
   - `.goreleaser.yaml` (siap pakai untuk build `ygg` CLI multi-platform + inject `-ldflags` versi dari `VERSION`)

VERIFIKASI:
- Validasi sintaks semua file YAML (`.github/workflows/*.yml`, `.goreleaser.yaml`, `Taskfile.yml`).
- Jangan lakukan `git push` atau mengubah branch remote apa pun.
- Laporkan daftar file yang dibuat dan instruksi singkat pengaturan Branch Protection Ruleset di GitHub UI untuk branch `main`.
```
