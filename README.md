<div align="center">
  <img src="design/brand/exports/yggdrasil-lockup-light.svg" alt="Yggdrasil Engine" width="340" />

  <h3>Code-First Multi-Tenant Business Application Engine</h3>
  <p>
    <strong>Go 1.27+ (Kernel)</strong> &middot; <strong>PostgreSQL 17 (RLS + UUIDv7)</strong> &middot; <strong>Protobuf / ConnectRPC</strong> &middot; <strong>Svelte 5 UI Kit</strong> &mdash; dibundel menjadi <strong>1 binary</strong> (<code>go:embed</code>).
  </p>

  <p>
    <a href="https://github.com/Setiawan-22/yggdrasil/releases/tag/v1.0.0-alpha.1"><img src="https://img.shields.io/badge/release-v1.0.0--alpha.1-16a34a?style=flat-square" alt="Release v1.0.0-alpha.1" /></a>
    <a href="https://github.com/Setiawan-22/yggdrasil/actions/workflows/ci.yml"><img src="https://img.shields.io/github/actions/workflow/status/Setiawan-22/yggdrasil/ci.yml?branch=main&style=flat-square&label=CI" alt="CI Status" /></a>
    <img src="https://img.shields.io/badge/Go-1.27%2B-00ADD8?style=flat-square&logo=go&logoColor=white" alt="Go 1.27+" />
    <img src="https://img.shields.io/badge/PostgreSQL-17-4169E1?style=flat-square&logo=postgresql&logoColor=white" alt="PostgreSQL 17" />
    <img src="https://img.shields.io/badge/Svelte-5%20Runes-FF3E00?style=flat-square&logo=svelte&logoColor=white" alt="Svelte 5" />
    <img src="https://img.shields.io/badge/License-MIT-slate?style=flat-square" alt="License" />
  </p>
</div>

---

**Yggdrasil Engine** adalah engine aplikasi bisnis *general-purpose* dan *code-first* agar developer maupun AI coding agent dapat langsung membangun logika domain tanpa menulis ulang fondasi enterprise: isolasi multi-tenant (PostgreSQL RLS), IAM/RBAC, workflow & approval, notifikasi, SSE realtime, vault & dynamic config, backup/restore terjadwal, kepatuhan privasi UU PDP, serta UI schema-driven.

> **AI Agent / Vibe Coding Friendly:** Mulai dari [AGENTS.md](AGENTS.md) — berisi peta repo, aturan arsitektur yang tidak boleh dilanggar, dan perintah verifikasi dalam satu halaman.

---

## Tampilan Aplikasi Referensi (`examples/helpdesk`)

Dibangun **100% hanya dari API publik** `kernel/` dan `ui/`:

| App Launcher & Navigasi | DynamicGrid, Filter & Status Badge |
| :---: | :---: |
| <img src="docs/assets/screenshots/home-launcher.png" alt="Yggdrasil App Launcher" /> | <img src="docs/assets/screenshots/tickets-grid.png" alt="DynamicGrid Tickets" /> |

| Workflow Diagram & Approval Policy | Queue Summary & Branch Isolation |
| :---: | :---: |
| <img src="docs/assets/screenshots/admin-workflow.png" alt="Workflow Diagram & Approval" /> | <img src="docs/assets/screenshots/queue-summary.png" alt="Queue Summary" /> |

<details>
<summary>Lihat tampilan Login & Workspace Gate</summary>
<p align="center">
  <img src="docs/assets/screenshots/login.png" alt="Sign in to Yggdrasil Engine" width="760" />
</p>
</details>

---

## Kapabilitas Utama

| Area | Paket / Fitur |
|---|---|
| **Multi-Tenancy & DB** | `kernel/txmanager`, `kernel/tenant`, PostgreSQL 17 `ENABLE + FORCE ROW LEVEL SECURITY`, `UUIDv7`, audit trigger otomatis dengan redaksi secret, `sqlc` |
| **Keamanan & IAM** | `kernel/iam` (JWT + session cookie, RBAC policy engine, cabang/org hierarchy, impersonasi aman), `kernel/vault` (envelope encryption AES-256-GCM) |
| **Workflow & Operasional** | `kernel/workflow` (state machine + visual diagram + dynamic approval policy), `kernel/notify` (email/SMTP/webhook), `kernel/realtime` (SSE), `kernel/outbox`, `kernel/jobs` (River) |
| **High Availability & Resiliency** | `kernel/ha` (advisory/lease leader election, event bus), `kernel/resiliency` (rate limiter, load shedder), `kernel/config` (live dynamic config) |
| **Ekstensibilitas & Data** | `kernel/customfield`, `kernel/collab` (komentar/aktivitas), `kernel/report` (WYSIWYG/CSV), `kernel/bulkio` (CSV/XLSX), `kernel/barcode`, `kernel/storage`, `kernel/webhook` |
| **Privasi, Backup & Eksternal** | `kernel/privacy` (UU PDP envelope PII + crypto-shredding + retention), `kernel/backup` (`pg_dump`/`pg_restore` + SHA-256 + scheduler), `kernel/modgrpc` (out-of-process gRPC + anti-SSRF) |
| **Frontend & Tooling** | `ui/` (Svelte 5 Runes, Tailwind v4, `DynamicForm`, `DynamicGrid`, `WorkflowDiagram`, Admin Console v1–v3), `cmd/ygg` (`new`, `gen`, `migrate`, `dev`, `build`, `db`) |

---

## Quickstart (< 15 Menit)

**Prasyarat:** Go `1.27+`, Node.js `22+`, pnpm `12+`, Docker, `sqlc`, dan `buf`.

```bash
# 1. Jalankan PostgreSQL 17 & Mailpit
docker compose up -d

# 2. Jalankan aplikasi referensi Helpdesk (server + UI)
go run ./cmd/ygg dev
```

Buka **`http://127.0.0.1:8080`** (login demo: `admin@acme.test` / `YggdrasilDemo!2026`, org: `acme`).  
Panduan membuat aplikasi/modul baru dari nol tersedia di [docs/guide/QUICKSTART.md](docs/guide/QUICKSTART.md).

---

## Struktur Repositori

```text
Yggdrasil/
├── .agents/skills/     # Skills untuk AI agent (yggdrasil-qc, antislop, golang-*, postgres-*, dll.)
├── cmd/ygg/            # CLI developer: new, gen, migrate, dev, build, db
├── kernel/             # Paket publik Go (txmanager, iam, workflow, privacy, backup, modgrpc, ...)
├── migrations/core/    # Migrasi SQL schema core (001–011, expand-only)
├── sql/queries/core/   # Query sqlc → kernel/db
├── proto/ygg/          # Kontrak Protobuf → gen/go, gen/ts
├── ui/                 # Yggdrasil UI Kit + App Shell + Admin Console v1–v3 (Svelte 5)
├── examples/helpdesk/  # Aplikasi referensi (hanya API publik kernel + ui)
├── deploy/             # Produksi: Dockerfile, docker-compose.prod.yml, Helm chart, systemd
├── design/             # Brand logo (VectorCraft), ERD (DrawDB), Mockup UI (Figcraft) & tokens
├── docs/               # Architecture, ERD v0.1–v0.4, ADR, PRD, Ops/DR, Guide, & Rules
├── AGENTS.md           # Panduan AI coding agent (dibaca otomatis di awal sesi)
└── docker-compose.yml  # Postgres 17 + Mailpit untuk dev lokal
```

---

## Dokumentasi Utama

- **Panduan Quickstart & AI Agent:** [docs/guide/QUICKSTART.md](docs/guide/QUICKSTART.md) &middot; [AGENTS.md](AGENTS.md)
- **Arsitektur & ERD:** [ARCHITECTURE.md](docs/blueprint/ARCHITECTURE.md) &middot; [ERD_V0_1](docs/blueprint/ERD_V0_1.md) &middot; [ERD_V0_2](docs/blueprint/ERD_V0_2.md) &middot; [ERD_V0_3](docs/blueprint/ERD_V0_3.md) &middot; [ERD_V0_4](docs/blueprint/ERD_V0_4.md)
- **Keputusan & Aturan:** [docs/adr/README.md](docs/adr/README.md) &middot; [ENGINEERING_RULES.md](docs/rules/ENGINEERING_RULES.md) &middot; [CONTRIBUTING.md](CONTRIBUTING.md)
- **Operasional & Rilis:** [BACKUP_AND_DR.md](docs/ops/BACKUP_AND_DR.md) &middot; [MIGRATION_AND_SEMVER.md](docs/ops/MIGRATION_AND_SEMVER.md) &middot; [DEV_ENVIRONMENT_AND_TOOLS.md](docs/ops/DEV_ENVIRONMENT_AND_TOOLS.md)
- **Roadmap & PRD:** [MASTER_PLAN.md](docs/prd/MASTER_PLAN.md) &middot; [v0.1](docs/prd/v0.1-walking-skeleton.md) &middot; [v0.2](docs/prd/v0.2-operasional.md) &middot; [v0.3](docs/prd/v0.3-ekstensibilitas.md) &middot; [v0.4](docs/prd/v0.4-hardening-rc.md)
