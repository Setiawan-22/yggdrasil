# Yggdrasil Engine

**Yggdrasil Engine** adalah engine aplikasi umum (*general-purpose*) dan *code-first* yang dirancang agar developer dapat langsung membangun logika bisnis tanpa menulis ulang fondasi aplikasi (multi-tenancy, IAM/Cedar, audit trail, job queue, outbox, kontrak Protobuf/ConnectRPC, dan UI schema-driven).

- **Scope Engine:** Kernel (Go + PostgreSQL) + Tooling (CLI `ygg`, Yggdrasil UI Kit SvelteKit, Testing Kit).
- **Status Fase Saat Ini:** **v0.1 Walking Skeleton + Referensi Helpdesk Selesai** → **Memasuki v0.2 Operasional, Kolaborasi & Admin Console v1** (lihat [v0.2-operasional.md](docs/prd/v0.2-operasional.md)).

---

## Struktur Repositori

```text
Yggdrasil/
├── design/
│   ├── erd/            # Desain skema database DrawDB & baseline SQL/DBML
│   └── mockup/         # Mockup UI Figcraft (Ui.figcraft)
├── docs/
│   ├── adr/            # Indeks & catatan Architecture Decision Records (ADR)
│   ├── archive/        # Arsip dokumen bernomor & prompt historis
│   ├── blueprint/      # Arsitektur terkunci (ARCHITECTURE.md) & ERD v0.1 (ERD_V0_1.md)
│   ├── ops/            # Panduan environment, CLI tools, MCP, & skills
│   ├── prd/            # Master Plan, PRD v0.0 Spike, Report v0.0, & PRD v0.1
│   ├── prompts/        # Prompt aktif untuk agent pekerja
│   └── rules/          # Aturan keras engineering, multi-agent, & antislop
├── spikes/             # Prototipe validasi risiko v0.0 (handover, RLS, Cedar, Proto-UI)
├── .editorconfig
├── .gitignore
└── README.md
```

---

## Dokumentasi Utama

- **Arsitektur & ERD:** [docs/blueprint/ARCHITECTURE.md](docs/blueprint/ARCHITECTURE.md) · [docs/blueprint/ERD_V0_1.md](docs/blueprint/ERD_V0_1.md) · [docs/blueprint/ERD_V0_2.md](docs/blueprint/ERD_V0_2.md)
- **Keputusan Arsitektur (ADR):** [docs/adr/README.md](docs/adr/README.md)
- **Aturan Engineering:** [docs/rules/ENGINEERING_RULES.md](docs/rules/ENGINEERING_RULES.md)
- **Dev Environment & Tools:** [docs/ops/DEV_ENVIRONMENT_AND_TOOLS.md](docs/ops/DEV_ENVIRONMENT_AND_TOOLS.md)
- **Roadmap & PRD:** [docs/prd/MASTER_PLAN.md](docs/prd/MASTER_PLAN.md) · [docs/prd/v0.0-spike-report.md](docs/prd/v0.0-spike-report.md) · [docs/prd/v0.1-walking-skeleton.md](docs/prd/v0.1-walking-skeleton.md) · [docs/prd/v0.2-operasional.md](docs/prd/v0.2-operasional.md)
