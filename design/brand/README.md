# Yggdrasil Engine — Brand & Logo Design Workspace

Folder ini disiapkan untuk **Logo / Brand Design Agent** yang bekerja melalui **VectorCraft MCP** (`vectorcraft-cli mcp`).

---

## 1. Struktur Folder

```text
design/brand/
├── README.md        # Brief desain & spesifikasi aset (dokumen ini)
├── sources/         # File master VectorCraft (.vectorcraft)
└── exports/         # Aset ekspor siap pakai (.svg, .png, favicon)
```

---

## 2. Filosofi & Identitas Produk

- **Nama:** **Yggdrasil Engine** (atau mark tunggal `Yggdrasil`)
- **Karakter Produk:** Engine aplikasi *code-first* berbasis **Go + PostgreSQL + SvelteKit** dengan arsitektur *modular monolith* dan hierarki **Tenant → Company → Branch** (`tree` / `ltree`).
- **Makna Visual (Pohon Dunia Yggdrasil × Engineering):**
  - Pohon / akar-cabang geometris yang **bersih, presisi, modern, dan terstruktur** (bukan ilustrasi fantasi rumit).
  - Dapat terbaca jelas pada ukuran kecil (**16×16 / 32×32 px** favicon & sidebar header) maupun besar (splash screen / README).
  - Hindari detail garis terlalu tipis agar tetap tajam saat di-render sebagai ikon aplikasi.

---

## 3. Palet Warna Resmi (Selaras `ui/src/app.css`)

| Peran | Mode Terang (*Light*) | Mode Gelap (*Dark*) |
|---|---|---|
| **Primary / Brand Emerald** | `#1B7A4A` | `#2FA86B` |
| **Primary Subtle** | `#E8F5EE` | `#132E21` |
| **Background / Surface** | `#F8F9F8` / `#FFFFFF` | `#0B0F0D` / `#121815` |
| **Wordmark / Ink** | `#111814` | `#F1F5F3` |
| **Muted Accent** | `#5B6660` | `#94A39B` |

---

## 4. Target Deliverable untuk Logo Agent

1. **File Master (`design/brand/sources/`):**
   - `yggdrasil-logo.vectorcraft` (dengan artboard terpisah atau layer rapi untuk masing-masing varian).
2. **Aset Ekspor (`design/brand/exports/`):**
   - `yggdrasil-mark.svg` — Logomark standalone (rasio 1:1, viewBox rapi, *path outlined*).
   - `yggdrasil-mark-dark.svg` — Varian untuk latar gelap (`#2FA86B`).
   - `yggdrasil-lockup-light.svg` & `yggdrasil-lockup-dark.svg` — Logomark + wordmark `Yggdrasil` (horizontal).
   - `yggdrasil-icon-512.png` & `yggdrasil-icon-192.png` — Ikon PNG transparan (untuk PWA/Tauri/README).
   - `favicon-32.png` — Verifikasi keterbacaan di ukuran kecil.
