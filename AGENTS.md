# AGENTS.md — Panduan untuk AI Coding Agent

File ini dibaca otomatis oleh AI coding agent (Antigravity, Claude Code, Codex, Cursor, dll.) di awal sesi. Isinya peta repo, aturan yang tidak boleh dilanggar, dan perintah verifikasi. Detail lengkap ada di dokumen yang ditautkan; jika ada konflik, **[docs/rules/ENGINEERING_RULES.md](docs/rules/ENGINEERING_RULES.md) selalu menang**.

---

## 1. Apa Ini

**Yggdrasil Engine** — engine aplikasi *code-first* untuk aplikasi bisnis multi-tenant: **Go (kernel) + PostgreSQL 17 + Protobuf/ConnectRPC + SvelteKit SPA (Svelte 5)**, dibangun jadi **1 binary** (`go:embed`).

- Status: **v0.4 selesai (RC)** — Kernel & UI Kit lengkap (IAM/RBAC, Workflow & Approval, Notification, SSE, Config/Vault, HA, Resiliency, Extensibility/Collab/Report/Barcode, Privacy/UU PDP, Backup/Restore, Out-of-Process gRPC Modules, Admin Console v1–v3, Docker/Helm/systemd, Supply-Chain CI).
- Aplikasi referensi: `examples/helpdesk` — dibangun **hanya** dari API publik `kernel/` + `ui/`. Jadikan contoh saat membuat modul baru.

## 2. Peta Repo

| Path | Isi |
|---|---|
| `kernel/` | Paket publik Go: `txmanager`, `iam` (authn + policy engine), `workflow`, `notify`, `realtime` (SSE), `config`, `vault`, `ha`, `resiliency`, `admin`, `privacy`, `backup`, `modgrpc`, `storage`, `report`, `bulkio`, `collab`, `customfield`, `webhook`, `barcode`, `outbox`, `jobs`, `query`, `errcontract`, `testkit`, dst. |
| `migrations/core/` | Migrasi SQL schema `core` (berurutan `00N_*.sql`, expand-only). |
| `sql/queries/core/` → `kernel/db/` | Query `sqlc` → kode Go hasil generate (**jangan edit `kernel/db/` manual**). |
| `proto/ygg/` → `gen/go`, `gen/ts` | Kontrak API Protobuf → hasil `buf generate` (**jangan edit `gen/` manual**). |
| `ui/` | Yggdrasil UI Kit + App Shell (Svelte 5 Runes, Tailwind v4, Bits UI, `DynamicForm`/`DynamicGrid`/`WorkflowDiagram`, Admin Console v1–v3 di `ui/src/routes/admin/`). |
| `cmd/ygg/` | CLI `ygg` (`new`, `gen`, `migrate`, `dev`, `build`, `db`, `doctor`). |
| `examples/helpdesk/` | App referensi (migrasi, proto, query, service, workflow, seeder, test HA & E2E). |
| `design/` | `erd/`, `mockup/` (Ui.figcraft + `tokens.md`), `brand/` (logo VectorCraft + SVG). |
| `docs/` | `blueprint/` (ARCHITECTURE, ERD v0.1/v0.2, ERROR_CONTRACT), `prd/`, `rules/`, `adr/`, `ops/`, `prompts/`. |

## 3. Aturan yang Tidak Boleh Dilanggar

**Batas Modifikasi Inti Engine (Business Module Scope — WAJIB)**
- Saat membangun aplikasi atau modul bisnis, **DILARANG keras menyentuh, mengubah, atau meng-override inti engine** (`kernel/`, `migrations/core/`, `sql/queries/core/`, `kernel/db/`, `proto/ygg/`, `gen/`, `cmd/ygg/`, maupun komponen inti `ui/src/lib/` & `ui/src/routes/admin/`).
- Agent harus **fokus sepenuhnya pada modul bisnis** (domain schema, query, proto, service, dan route/halaman aplikasi sendiri) hanya menggunakan API publik `kernel/` dan `ui/` seperti pada `examples/helpdesk/`.
- Jika ditemukan bug, kekurangan fitur, atau keterbatasan di inti engine: **JANGAN membuat *workaround* atau *patch* internal di modul bisnis** — **hentikan perubahan pada inti engine**, laporkan/catat temuan tersebut agar diperbaiki langsung di repositori/paket inti engine secara terpusat.

**Database & multi-tenancy**
- Semua query bisnis lewat `TxManager` (`WithinTx` / `WithinSystemTx`), **bukan** `*pgxpool.Pool` langsung.
- Tabel baru ber-`tenant_id`: `id UUIDv7` (`core.uuidv7()`), `version`, `created_at`, `updated_at`, `deleted_at`, `ENABLE` + `FORCE ROW LEVEL SECURITY` dengan `NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid`, composite FK `(tenant_id, id)`, index di setiap FK, dan audit trigger.
- Migrasi **expand/contract** saja: tidak ada `DROP`/`RENAME` kolom yang masih dipakai binary aktif.
- Mutasi data + `outbox_events` + job River harus dalam **satu** transaksi.
- Modul aplikasi tidak membuat tabel workflow/approval/notifikasi sendiri — pakai `core.*` via `kernel/workflow` & `kernel/notify`.

**API, IAM & error**
- Setiap handler RPC wajib cek otorisasi di server; identitas hanya dari sesi/JWT terverifikasi (**jangan pernah** percaya header `X-Tenant-Id`/`X-User-Id`).
- Error ke client pakai `kernel/errcontract` (`code`, `i18n_key`, `params`, `field_errors[]`, `trace_id`); jangan bocorkan SQL/stack trace.
- Protobuf **additive-only** (`buf breaking` wajib lulus); validasi via `buf.validate`.
- Secret/plaintext vault tidak boleh muncul di `slog`, respons API, atau `core.audit_logs`.

**Frontend (`ui/`)**
- Svelte 5 Runes saja (`$state`, `$derived`, `$effect`, `$props`); dilarang `export let`, `$:`, `createEventDispatcher`, `<svelte:component>`.
- Ke backend hanya lewat client ConnectRPC hasil generate; dilarang `fetch()` manual ke endpoint bisnis (pengecualian: stream SSE `/api/v1/realtime/events`).
- Warna hanya token `--ygg-*` (lihat `ui/src/app.css`, `design/mockup/tokens.md`); dilarang hardcode hex/rgb.
- **Konsistensi Desain & Estetika (WAJIB):** Halaman modul bisnis harus seragam dengan `examples/helpdesk/` dan mockup `design/mockup/Ui.figcraft` — wajib memakai komponen UI Kit bawaan (`DynamicGrid`, `DynamicForm` + Draft Auto-Save, `DynamicDetail`, `Autocomplete`, `Dialog`, `Card`, `Badge`, `WorkflowDiagram`, `CollaborationPanel`, `YggBarcode`) dan hanya mengganti data, schema, dan label domain. **Dilarang** membuat gaya visual, palet warna, atau layout baru yang menyimpang dari estetika engine.
- Teks UI **tidak boleh** memuat kata "Cedar" — gunakan "Peran & Hak Akses", "Aturan Akses", "Uji Hak Akses" (dijaga `ui/src/lib/admin-terminology.test.ts`).

**Kode**
- Tanpa abstraksi prematur, kode spekulatif "untuk nanti", atau dead code. Interface hanya untuk driver resmi (Storage, Notifier, KeyProvider, dll.). Komentar menjelaskan *mengapa*.

## 4. Perintah Verifikasi & Aturan Tegas RunBay MCP

> [!CAUTION]
> **INSTRUKSI TEGAS — WAJIB DIPATUHI:**
> 1. **Agent / Subagent hanya menulis & mengedit kode (`read_file`, `write_file`, `edit_file`).**
> 2. **SEMUA aktivitas terminal** (menjalankan test, build, codegen `sqlc`/`buf`, docker, server dev, CI watcher, hingga perintah git/PR) **WAJIB dijalankan melalui RunBay MCP** (`runbay:run_action` untuk tugas berulang seperti `verify-all`, `codegen`, `build`, `run`, `e2e-helpdesk`, atau `runbay:run_once` untuk perintah ad-hoc), agar tidak ada pekerjaan berulang dan seluruh log/status bisa dipantau & dijalankan ulang cukup sekali klik di GUI RunBay.
> 3. Jangan membuka/menutup terminal shell biasa kecuali di environment CI/sandbox yang tidak memiliki RunBay MCP.

```powershell
docker compose up -d                       # Postgres 17 (127.0.0.1:5432) + Mailpit (127.0.0.1:1025 SMTP, :8025 UI)

go vet ./...
go test -count=1 ./kernel/... ./examples/helpdesk/...   # butuh Postgres dari docker compose
sqlc diff                                                # nol drift SQL ↔ kernel/db
buf lint; buf format -d --exit-code; buf breaking --against '.git#branch=main'

pnpm --dir ui check    # wajib 0 errors, 0 warnings
pnpm --dir ui test
pnpm --dir ui build
```

- **`-race`** butuh CGO; host Windows biasanya tidak punya — andalkan CI Linux (`Go Vet & Race Tests`) atau jalankan di container `golang` Linux.
- E2E Helpdesk (server harus jalan): `BASE_URL=http://127.0.0.1:8080 MAILPIT_URL=http://127.0.0.1:8025 node ui/scripts/e2e-helpdesk.mjs`.
- Setelah ubah `.proto` → `buf generate`; setelah ubah SQL query → `sqlc generate`. Commit hasil generate bersama sumbernya.

## 5. Alur Kerja

1. Baca PRD fase terkait (`docs/prd/v0.4-hardening-rc.md` / fase aktif) dan ERD terkait (`docs/blueprint/ERD_V0_1.md`–`ERD_V0_4.md`) sebelum menulis kode.
2. Branch dari `main`: `feat/…`, `fix/…`, `docs/…`, `chore/…`, `ci/…`. **Dilarang push langsung ke `main`** — semua lewat PR, CI wajib hijau (lihat [CONTRIBUTING.md](CONTRIBUTING.md)).
3. Commit: Conventional Commits, mis. `feat(kernel): …`, `fix(ui): …`.
4. Sebelum PR: jalankan perintah §4 dan checklist skill `yggdrasil-qc`.

## 6. Jebakan yang Sering Terjadi

- `pnpm --dir ui build` menimpa `ui/build/index.html` (placeholder `go:embed`). Jika hanya commit source, kembalikan dengan `git checkout -- ui/build/index.html`.
- Test berbasis waktu (lease TTL, SSE) harus toleran terhadap beban `-race` di CI — jangan pakai TTL puluhan milidetik untuk asersi eksklusivitas.
- Server dev di LAN: set `YGG_LISTEN_ADDR=0.0.0.0:8080` dan tambahkan origin LAN ke `YGG_ALLOWED_ORIGINS`. Vault butuh `YGG_VAULT_MASTER_KEY`.
- Binary/artefak lokal (`server.exe`, `.ygg-tmp/`) jangan di-commit.

## 7. Skills di `.agents/skills/`

| Kebutuhan | Skill |
|---|---|
| Review/QC PR & milestone | `yggdrasil-qc` (wajib), `antislop`, `security-audit` |
| Go idiomatik & test | `golang-patterns`, `golang-testing` |
| PostgreSQL & migrasi | `postgres-patterns`, `database-migrations` |
| Playwright E2E | `e2e-testing` |
| Polish UI | `unslop` |

> [!NOTE]
> `golang-*`, `postgres-patterns`, `database-migrations`, dan `e2e-testing` berasal dari ECC dan bersifat umum. Bila sarannya bertentangan dengan aturan §3 (mis. tool migrasi lain, query di luar `TxManager`), **ikuti aturan Yggdrasil**.
