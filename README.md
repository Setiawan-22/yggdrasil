# Yggdrasil Engine

**Yggdrasil Engine** adalah engine aplikasi umum (*general-purpose*) dan *code-first* yang dirancang agar developer dapat langsung membangun logika bisnis tanpa menulis ulang fondasi aplikasi (multi-tenancy, IAM/Cedar, audit trail, job queue, outbox, kontrak Protobuf/ConnectRPC, dan UI schema-driven).

- **Scope Engine:** Kernel (Go + PostgreSQL) + Tooling (CLI `ygg`, Yggdrasil UI Kit SvelteKit, Testing Kit).
- **Status Fase Saat Ini:** **v0.2-alpha Selesai** (Workflow & Approval, Notification, SSE Realtime, Config & Vault, HA multi-instance, Resiliency, Impersonasi, Admin Console v1) → **v0.2-beta: QA & stabilisasi** (lihat [v0.2-operasional.md](docs/prd/v0.2-operasional.md)).
- **AI Agent / Vibe Coding:** mulai dari [AGENTS.md](AGENTS.md) — peta repo, aturan wajib, dan perintah verifikasi dalam satu halaman.

---

## Struktur Repositori

```text
Yggdrasil/
├── .agents/skills/     # Skills untuk AI agent (yggdrasil-qc, golang-*, postgres-*, e2e-testing, dll.)
├── cmd/ygg/            # CLI developer: new, gen, migrate, dev, build
├── kernel/             # Paket publik Go (txmanager, iam, workflow, notify, realtime, config, vault, ha, ...)
├── migrations/core/    # Migrasi SQL schema core (expand-only)
├── sql/queries/core/   # Query sqlc → kernel/db
├── proto/ygg/          # Kontrak Protobuf → gen/go, gen/ts
├── ui/                 # Yggdrasil UI Kit + App Shell + Admin Console (Svelte 5)
├── examples/helpdesk/  # Aplikasi referensi (hanya API publik kernel + ui)
├── design/
│   ├── brand/          # Logo resmi (master VectorCraft + ekspor SVG/PNG)
│   ├── erd/            # Desain skema database DrawDB & baseline SQL/DBML
│   └── mockup/         # Mockup UI Figcraft (Ui.figcraft) & design tokens
├── docs/
│   ├── adr/            # Architecture Decision Records
│   ├── blueprint/      # ARCHITECTURE, ERD v0.1 & v0.2, ERROR_CONTRACT
│   ├── ops/            # Panduan environment, CLI tools, MCP, & skills
│   ├── prd/            # Master Plan & PRD per fase (v0.0–v0.2)
│   ├── prompts/        # Prompt aktif untuk agent pekerja
│   └── rules/          # Aturan keras engineering
├── spikes/             # Prototipe validasi risiko v0.0
├── AGENTS.md           # Panduan AI coding agent (CLAUDE.md mengarah ke sini)
├── CONTRIBUTING.md
└── docker-compose.yml  # Postgres 17 + Mailpit untuk dev lokal
```

---

## Dokumentasi Utama

- **Arsitektur & ERD:** [docs/blueprint/ARCHITECTURE.md](docs/blueprint/ARCHITECTURE.md) · [docs/blueprint/ERD_V0_1.md](docs/blueprint/ERD_V0_1.md) · [docs/blueprint/ERD_V0_2.md](docs/blueprint/ERD_V0_2.md) · [docs/blueprint/ERD_V0_3.md](docs/blueprint/ERD_V0_3.md)
- **Keputusan Arsitektur (ADR):** [docs/adr/README.md](docs/adr/README.md)
- **Panduan AI Agent:** [AGENTS.md](AGENTS.md)
- **Aturan Engineering:** [docs/rules/ENGINEERING_RULES.md](docs/rules/ENGINEERING_RULES.md) · [CONTRIBUTING.md](CONTRIBUTING.md)
- **Dev Environment & Tools:** [docs/ops/DEV_ENVIRONMENT_AND_TOOLS.md](docs/ops/DEV_ENVIRONMENT_AND_TOOLS.md)
- **Roadmap & PRD:** [docs/prd/MASTER_PLAN.md](docs/prd/MASTER_PLAN.md) · [docs/prd/v0.0-spike-report.md](docs/prd/v0.0-spike-report.md) · [docs/prd/v0.1-walking-skeleton.md](docs/prd/v0.1-walking-skeleton.md) · [docs/prd/v0.2-operasional.md](docs/prd/v0.2-operasional.md) · [docs/prd/v0.3-ekstensibilitas.md](docs/prd/v0.3-ekstensibilitas.md)
