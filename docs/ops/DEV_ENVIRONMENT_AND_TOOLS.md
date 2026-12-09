# Yggdrasil — Dev Environment, Tools, MCP & Skills Guide

Dokumen ini menjadi acuan bagi **Setup Agent** maupun developer untuk memeriksa, memasang, dan memverifikasi seluruh kebutuhan tools CLI, MCP/plugin, serta skills di lingkungan pengembangan Yggdrasil.

---

## 1. CLI Tools Wajib di Mesin Dev (v0.0 – v0.1)

| Tool | Versi Minimal | Fungsi | Perintah Verifikasi |
|---|---|---|---|
| **Git** | terbaru | Version control | `git --version` |
| **Go** | 1.23+ | Bahasa inti Kernel & CLI `ygg` | `go version` |
| **Docker Desktop** | terbaru | Menjalankan PostgreSQL 17 & Mailpit lokal | `docker --version` & `docker compose version` |
| **buf** | terbaru | Lint, breaking-change check, & codegen Protobuf/ConnectRPC | `buf --version` |
| **sqlc** | terbaru | Codegen SQL ke Go type-safe (`pgx`) | `sqlc version` |
| **Node.js** | 22 LTS+ | Runtime tooling frontend | `node -v` |
| **pnpm** | 9+ | Package manager UI Kit & App Shell SvelteKit | `pnpm -v` |
| **psql** *(opsional)* | 17 | Inspeksi manual DB lokal (bisa juga via `docker exec`) | `psql --version` |

### CLI Tambahan (Baru Wajib di Fase Platform)
- **Rust & Cargo** (terbaru) — untuk `#17 Device Bridge` daemon & shell desktop Tauri.
- **Tauri CLI** (`@tauri-apps/cli` / `cargo-tauri`) — untuk membungkus SvelteKit SPA menjadi aplikasi desktop.
- **Capacitor CLI** — untuk target mobile Android/iOS.

---

## 2. MCP Servers & Marketplace Plugins

| Nama | Status / Peran | Target Pengguna | Catatan |
|---|---|---|---|
| **RunBay MCP** | Terpasang | Semua Agent | **WAJIB untuk semua aktivitas terminal** (server dev, build, codegen, test lokal, skrip PowerShell, & pemantauan CI) melalui `run_action` / `run_once` agar cukup klik ulang di GUI RunBay dan hemat token. Agent/subagent fokus tulis & edit kode saja. |
| **VectorCraft MCP** | Terpasang | Logo / Brand Agent | Membuat & mengekspor aset vektor logo/brand (`design/brand/`) dengan live preview via `vectorcraft --control 7979` atau mode headless. |
| **Figcraft MCP** | Terpasang | Assistant & UI Agent | Membaca desain dari `design/mockup/Ui.figcraft` untuk ekstraksi design token & layout. |
| **Context7** | Terpasang | Semua Agent | Menarik dokumentasi versi terbaru (`Svelte 5`, `Tailwind v4`, `Bits UI`, `ConnectRPC`, `cedar-go`, `River`, `Tauri v2`). |
| **Chrome DevTools** | Terpasang | Frontend Agent | Debugging DOM, console error, network ConnectRPC, dan audit UI di browser. |
| **Modern Web Guidance** | Terpasang | Frontend Agent | Standar HTML/CSS/JS modern untuk komponen UI Kit. |
| **drawDB MCP** | Terpasang (Docker lokal) | Assistant & DB Agent | Editor ERD & ekspor SQL/DBML via Streamable HTTP (`127.0.0.1:3000` lokal-only, GUI di `0.0.0.0:8081:80` agar bisa diakses via IP LAN). Image dipin ke `ghcr.io/anatoly-lab/drawdb-mcp@sha256:766eb39548e74214cd07128c223833ce564acd69ff497cbff7fc594a9156de55` (v1.5.0 — memerlukan tab browser GUI terbuka untuk koneksi WebSocket `/remote-control`), tanpa `--restart unless-stopped`. |

> [!NOTE]
> Untuk menjalankan proses panjang/berulang di mesin dev (menyalakan server Helpdesk, `docker compose`, test suite, build), **selalu gunakan RunBay MCP** agar tampil di GUI RunBay. Untuk inspeksi cepat atau saat CI/sandbox tanpa RunBay, jalankan langsung via terminal (`docker exec`, `go test`, `buf`, `sqlc`) agar deterministik.

---

## 3. Skills & Guardrails (Internal & Eksternal)

### A. Aturan & Skill Internal Repo (Wajib Dibuat & Dipatuhi Sejak v0.0)
1. **`docs/rules/ENGINEERING_RULES.md`** — Aturan wajib Go, `TxManager`, RLS `SET LOCAL`, `sqlc`, Protobuf additive-only, format error standar, Svelte 5 runes, serta aturan **Antislop**.
2. **Skill: Yggdrasil Security & Invariant Audit** *(dibuat di `.agents/skills/` atau `.gemini/` saat v0.1)* — Memeriksa kebocoran `SET LOCAL` di pool `pgx`, bypass `TxManager`, celah policy Cedar, dan race condition Outbox/Sequence.

### B. Evaluasi Skill / Agent Eksternal
| Skill / Tool | Fase Pakai | Peran |
|---|---|---|
| **Antislop** | **Sejak v0.0** | Diterapkan sebagai aturan di `ENGINEERING_RULES.md` dan checklist reviewer agar agent tidak menghasilkan boilerplate, wrapper kosong, atau komentar berlebih. |
| **Agentic Bughunter** | **v0.1+** (Reviewer Agent) | Dijalankan oleh *Reviewer Agent* terpisah setelah fitur/PR selesai untuk mencari bug logika & edge case. Tidak digabung ke agent pembuat fitur. |
| **Security-Audit Skill** (mis. Cloudflare) | **v0.1+** (Reviewer Agent) | Dipakai sebagai checklist dasar (XSS, SQLi, SSRF, auth) yang dipadukan dengan checklist invariant Yggdrasil. |
| **Strix Pentest AI Agent** | **v0.4 Hardening / RC** | Pentest dinamis terhadap API, Auth, Webhooks, dan Multi-Tenancy yang sudah berjalan lengkap. **Hanya dijalankan di environment lokal/staging milik sendiri.** |

> [!CAUTION]
> Jika mengimpor skill komunitas/eksternal dari GitHub, review seluruh isi instruksinya sebelum diaktifkan di workspace untuk memastikan tidak ada konflik dengan `ENGINEERING_RULES.md`.

---

## 4. Tugas Setup Agent (Checklist Pemeriksaan Awal)

Saat diminta memeriksa environment, Setup Agent harus:
1. Mengecek ketersediaan dan versi seluruh CLI di Bagian 1.
2. Melaporkan mana yang belum terpasang atau versinya di bawah standar, beserta perintah instalasi yang direkomendasikan untuk Windows (`winget` / `scoop` / `go install` / `npm`).
3. Memverifikasi Docker daemon aktif dan port standar (`5432` Postgres, `8025`/`1025` Mailpit, `8080` Go API, `5173` Vite) tidak bentrok.
4. Tidak mengubah kode aplikasi atau menginstal software sistem tanpa izin user (hanya cek & lapor, atau pasang jika user menyetujui).
