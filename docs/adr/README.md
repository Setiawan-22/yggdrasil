# Architecture Decision Records (ADR) — Index

Direktori ini menyimpan catatan keputusan arsitektur (*Architecture Decision Records*) untuk **Yggdrasil Engine**. Keputusan fondasi awal (`ADR-001` s.d. `ADR-021` dan standar UI `ADR-022`) telah dikunci di [ARCHITECTURE.md](../blueprint/ARCHITECTURE.md#L70-L100). Setiap perubahan terhadap keputusan terkunci tersebut wajib dibuatkan berkas ADR baru di folder ini.

## Indeks Keputusan Arsitektur Terkunci

| ID | Keputusan | Sumber | Status |
|---|---|---|---|
| **ADR-001** | Model Modul Hybrid (In-Process Compile-Time + Graceful Handover + gRPC Out-of-Process) | [ARCHITECTURE.md](../blueprint/ARCHITECTURE.md#L72) | Accepted (Locked) |
| **ADR-002** | Modular Monolith, Batteries-Included (1 Binary Go + PostgreSQL + Driver Interfaces) | [ARCHITECTURE.md](../blueprint/ARCHITECTURE.md#L73) | Accepted (Locked) |
| **ADR-003** | Multi-Tenancy (1 Schema per Modul, RLS `SET LOCAL`, `ltree`/Closure Table, Tenant Router) | [ARCHITECTURE.md](../blueprint/ARCHITECTURE.md#L74) | Accepted (Locked) |
| **ADR-004** | Invariant di Level Database (RLS, Audit Trigger, Soft Delete Ter-generate) | [ARCHITECTURE.md](../blueprint/ARCHITECTURE.md#L75) | Accepted (Locked) |
| **ADR-005** | Kontrak Antar-Modul Ketat (Protobuf API, Transactional Outbox, Reference Registry) | [ARCHITECTURE.md](../blueprint/ARCHITECTURE.md#L76) | Accepted (Locked) |
| **ADR-006** | API Single-Source-of-Truth (`.proto` → Go, TS, JSON HTTP, OpenAPI, `protovalidate`, UI Metadata) | [ARCHITECTURE.md](../blueprint/ARCHITECTURE.md#L77) | Accepted (Locked) |
| **ADR-007** | IAM Built-In (Opaque Session / JWT / MFA / Passkey) + Cedar (`cedar-go`) Authz | [ARCHITECTURE.md](../blueprint/ARCHITECTURE.md#L78) | Accepted (Locked) |
| **ADR-008** | Offline-Ready dari Kernel (`UUIDv7` + `version` Optimistic Locking + Server-Authoritative Sync) | [ARCHITECTURE.md](../blueprint/ARCHITECTURE.md#L79) | Accepted (Locked) |
| **ADR-009** | Developer Experience (Library Go + CLI `ygg`) | [ARCHITECTURE.md](../blueprint/ARCHITECTURE.md#L80) | Accepted (Locked) |
| **ADR-010** | Kompatibilitas Versi (Protobuf Additive-Only via `buf breaking`, Client Capability & Force Update) | [ARCHITECTURE.md](../blueprint/ARCHITECTURE.md#L81) | Accepted (Locked) |
| **ADR-011** | Jobs & Workflow Transaksional (State Machine Deklaratif + Approval dengan Guard Cedar) | [ARCHITECTURE.md](../blueprint/ARCHITECTURE.md#L82) | Accepted (Locked) |
| **ADR-012** | Decimal Lintas Bahasa (`shopspring/decimal`/`apd` + `decimal.js` dengan Golden-Test JSON) | [ARCHITECTURE.md](../blueprint/ARCHITECTURE.md#L83) | Accepted (Locked) |
| **ADR-013** | Subsistem Kernel (Notification, Webhooks, Custom Fields JSONB, Bulk IO di atas Jobs + Outbox) | [ARCHITECTURE.md](../blueprint/ARCHITECTURE.md#L84) | Accepted (Locked) |
| **ADR-014** | Desktop vs Web & API Container (100% Logika di Go, SvelteKit SPA untuk Web & Tauri) | [ARCHITECTURE.md](../blueprint/ARCHITECTURE.md#L85) | Accepted (Locked) |
| **ADR-015** | Identitas Global (`users` Non-RLS) vs Keanggotaan Tenant (`tenant_memberships` RLS) | [ARCHITECTURE.md](../blueprint/ARCHITECTURE.md#L86) | Accepted (Locked) |
| **ADR-016** | `TxManager` (Unit of Work) untuk Semua Akses DB, Outbox, dan Job Queue | [ARCHITECTURE.md](../blueprint/ARCHITECTURE.md#L87) | Accepted (Locked) |
| **ADR-017** | Kontrak Error Terstandar (`code`, `i18n_key`, `params`, `field_errors[]`, `trace_id`) | [ARCHITECTURE.md](../blueprint/ARCHITECTURE.md#L88) | Accepted (Locked) |
| **ADR-018** | Idempotent Seeder Berbasis Versi/Checksum | [ARCHITECTURE.md](../blueprint/ARCHITECTURE.md#L89) | Accepted (Locked) |
| **ADR-019** | Tipe Principal Cedar (`User`, `ServiceAccount`, `System`) | [ARCHITECTURE.md](../blueprint/ARCHITECTURE.md#L90) | Accepted (Locked) |
| **ADR-020** | `SequenceService` Atomik per Tenant/Cabang/Periode | [ARCHITECTURE.md](../blueprint/ARCHITECTURE.md#L91) | Accepted (Locked) |
| **ADR-021** | Orkestrasi Lokal `ygg dev` (Postgres, Mailpit, Go Hot-Reload, Vite HMR) | [ARCHITECTURE.md](../blueprint/ARCHITECTURE.md#L92) | Accepted (Locked) |
| **ADR-022** | Standarisasi UI "Schema-First Hybrid" (`schema` / `builtin` / `remote`, Svelte 5 Runes) | [ARCHITECTURE.md](../blueprint/ARCHITECTURE.md#L96-L100) | Accepted (Locked) |
