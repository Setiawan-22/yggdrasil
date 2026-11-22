# Yggdrasil UI Kit — Design Tokens (`v0.1`)

Extracted from `00_Design_System` (`Tokens_Light` & `Tokens_Dark`) in [`Ui.figcraft`](./Ui.figcraft) for **Svelte 5 + Bits UI + Tailwind CSS v4**.

---

## 1. Semantic Color Tokens (`--ygg-*`)

| Token | Light Hex | Dark Hex | Usage |
| :--- | :--- | :--- | :--- |
| `--ygg-bg` | `#F8F9F8` | `#0B0F0D` | App canvas / viewport background |
| `--ygg-surface` | `#FFFFFF` | `#121815` | Cards, panels, tables, modals, topbar, sidebar |
| `--ygg-surface-muted` | `#F1F4F2` | `#1A221E` | Table headers, zebra rows, subtle inputs, secondary pills |
| `--ygg-primary` | `#1B7A4A` | `#2FA86B` | Primary actions, active nav, selected borders, links |
| `--ygg-primary-fg` | `#FFFFFF` | `#07140D` | Foreground text/icons on `--ygg-primary` |
| `--ygg-primary-subtle` | `#E8F5EE` | `#132E21` | Selected row/tree item fill, subtle primary badges |
| `--ygg-text` | `#111814` | `#F1F5F3` | Primary body & heading text |
| `--ygg-text-muted` | `#5B6660` | `#94A39B` | Secondary labels, captions, metadata, table headers |
| `--ygg-border` | `#DCE2DE` | `#26302B` | Hairline dividers, card borders, input strokes |
| `--ygg-border-focus` | `#1B7A4A` | `#2FA86B` | Focus rings (`2px`) and active input borders |
| `--ygg-success` | `#15803D` | `#4ADE80` | Success text, active/synced indicators |
| `--ygg-success-bg` | `#ECFDF3` | `#112E1D` | Success toast & active status pill background |
| `--ygg-warning` | `#B45309` | `#FBBF24` | Warning text, offline-queue / invited / high priority |
| `--ygg-warning-bg` | `#FFFBEB` | `#33240D` | Warning toast & pill background |
| `--ygg-danger` | `#DC2626` | `#F87171` | Destructive actions, urgent priority, server validation errors |
| `--ygg-danger-bg` | `#FEF2F2` | `#3B1518` | Error toast, validation banner, disabled/urgent pill background |

---

## 2. Typography (`Rubik`)

- **Primary Font Family:** `Rubik`, system-ui, -apple-system, sans-serif
- **Numeric Style:** `font-variant-numeric: tabular-nums` (`tnum`) for ticket numbers, costs, timestamps, and table columns.

| Style Name | Size | Line Height | Weight | Letter Spacing | Usage |
| :--- | :--- | :--- | :--- | :--- | :--- |
| `Display/24` | `24px` | `32px` | `700` (Bold) | `-0.02em` | Page titles, KPI figures |
| `Heading/20` | `20px` | `28px` | `600` (SemiBold) | `-0.01em` | Modal titles, section headings |
| `Title/16` | `16px` | `22px` | `600` (SemiBold) | `0` | Card headers, panel titles |
| `Body/14` | `14px` | `20px` | `400` / `500` | `0` | Form inputs, buttons, body copy |
| `Caption/12` | `12px` | `16px` | `400` / `500` | `0` | Subtitles, metadata, breadcrumbs, helper text |
| `Micro/11` | `11px` | `16px` | `500` / `600` | `+0.04em` (headers) | Table column headers, badges, micro status |

---

## 3. Border Radius (`--ygg-radius-*`)

| Token | Value | Usage |
| :--- | :--- | :--- |
| `--ygg-radius-sm` | `4px` | Checkboxes, small inline tags |
| `--ygg-radius-md` | `8px` | Buttons (`height: 38px`), inputs, dropdowns, tree rows, toast banners |
| `--ygg-radius-lg` | `12px` | Cards, data table containers, floating sidebar, modals |
| `--ygg-radius-full` | `9999px` | Status pills, role badges, filter chips, avatars, switches |

---

## 4. Spacing Scale (`--ygg-space-*`)

| Token | Value |
| :--- | :--- |
| `--ygg-space-1` | `4px` |
| `--ygg-space-2` | `8px` |
| `--ygg-space-3` | `12px` |
| `--ygg-space-4` | `16px` |
| `--ygg-space-5` | `20px` |
| `--ygg-space-6` | `24px` |
| `--ygg-space-8` | `32px` |
| `--ygg-space-12` | `48px` |

### Layout Shell Constants
- **Global Topbar Height:** `60px`
- **Floating Sidebar Width:** `240px` (expanded) / `64px` (collapsed icon-rail)
- **Desktop Canvas Reference:** `1440px × 900px` (`ContentViewport` inner max width: `1136px`)

---

## 5. Elevation / Shadows

| Style Name | CSS Value | Usage |
| :--- | :--- | :--- |
| `Shadow/Sm` | `0 1px 2px rgba(17, 24, 20, 0.06), 0 1px 3px rgba(17, 24, 20, 0.04)` | Cards, floating sidebar, dropdown popovers |
| `Shadow/Modal` | `0 16px 40px rgba(11, 15, 13, 0.16), 0 4px 12px rgba(11, 15, 13, 0.08)` | Dialogs & export/report modals |

---

## 6. Tailwind CSS v4 Ready Snippet (`app.css`)

```css
@import "tailwindcss";

:root {
  --ygg-bg: #F8F9F8;
  --ygg-surface: #FFFFFF;
  --ygg-surface-muted: #F1F4F2;
  --ygg-primary: #1B7A4A;
  --ygg-primary-fg: #FFFFFF;
  --ygg-primary-subtle: #E8F5EE;
  --ygg-text: #111814;
  --ygg-text-muted: #5B6660;
  --ygg-border: #DCE2DE;
  --ygg-border-focus: #1B7A4A;
  --ygg-success: #15803D;
  --ygg-success-bg: #ECFDF3;
  --ygg-warning: #B45309;
  --ygg-warning-bg: #FFFBEB;
  --ygg-danger: #DC2626;
  --ygg-danger-bg: #FEF2F2;
}

[data-theme="dark"] {
  --ygg-bg: #0B0F0D;
  --ygg-surface: #121815;
  --ygg-surface-muted: #1A221E;
  --ygg-primary: #2FA86B;
  --ygg-primary-fg: #07140D;
  --ygg-primary-subtle: #132E21;
  --ygg-text: #F1F5F3;
  --ygg-text-muted: #94A39B;
  --ygg-border: #26302B;
  --ygg-border-focus: #2FA86B;
  --ygg-success: #4ADE80;
  --ygg-success-bg: #112E1D;
  --ygg-warning: #FBBF24;
  --ygg-warning-bg: #33240D;
  --ygg-danger: #F87171;
  --ygg-danger-bg: #3B1518;
}

@theme inline {
  --color-ygg-bg: var(--ygg-bg);
  --color-ygg-surface: var(--ygg-surface);
  --color-ygg-surface-muted: var(--ygg-surface-muted);
  --color-ygg-primary: var(--ygg-primary);
  --color-ygg-primary-fg: var(--ygg-primary-fg);
  --color-ygg-primary-subtle: var(--ygg-primary-subtle);
  --color-ygg-text: var(--ygg-text);
  --color-ygg-text-muted: var(--ygg-text-muted);
  --color-ygg-border: var(--ygg-border);
  --color-ygg-border-focus: var(--ygg-border-focus);
  --color-ygg-success: var(--ygg-success);
  --color-ygg-success-bg: var(--ygg-success-bg);
  --color-ygg-warning: var(--ygg-warning);
  --color-ygg-warning-bg: var(--ygg-warning-bg);
  --color-ygg-danger: var(--ygg-danger);
  --color-ygg-danger-bg: var(--ygg-danger-bg);

  --font-sans: "Rubik", ui-sans-serif, system-ui, sans-serif;

  --radius-sm: 4px;
  --radius-md: 8px;
  --radius-lg: 12px;
  --radius-full: 9999px;

  --spacing-1: 4px;
  --spacing-2: 8px;
  --spacing-3: 12px;
  --spacing-4: 16px;
  --spacing-5: 20px;
  --spacing-6: 24px;
  --spacing-8: 32px;
  --spacing-12: 48px;
}
```
