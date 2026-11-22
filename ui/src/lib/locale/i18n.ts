export type SupportedLocale = "en-US" | "id-ID";

const LOCALE_STORAGE_KEY = "ygg-locale";
const DEFAULT_LOCALE: SupportedLocale = "en-US";

const DEFAULT_MESSAGES: Record<string, Record<string, string>> = {
  "en-US": {
    // Error contract & Go kernel keys (matching kernel/locale/i18n.go + kernel/*)
    "err.validation.failed":
      "Validation failed ({count, plural, one {# error} other {# errors}}).",
    "err.validation.required": "Field {field} is required.",
    "err.validation.min_len": "Field {field} is too short.",
    "err.validation.max_len": "Field {field} is too long.",
    "err.validation.string.min_len": "Field {field} is too short.",
    "err.validation.string.max_len": "Field {field} is too long.",
    "err.validation.string.email": "Field {field} must be a valid email address.",
    "err.validation.string.pattern": "Field {field} does not match the required format.",
    "err.validation.string.uuid": "Field {field} must be a valid UUID.",
    "err.validation.invalid_decimal": "Field {field} must be a valid decimal number.",
    "err.validation.division_by_zero": "Division by zero is not allowed.",
    "err.validation.precision_exceeded":
      "Amount exceeds minor unit precision ({scale}) for {currency}.",
    "err.validation.out_of_range": "Value is out of supported range.",
    "err.validation.unsupported_currency": "Currency {currency} is not supported.",
    "err.validation.invalid_timestamp": "Invalid timestamp format.",
    "err.validation.invalid_timezone": "Invalid IANA timezone.",
    "err.validation.invalid_trace_id": "Invalid trace identifier.",
    "err.validation.invalid_version": "Invalid version number.",
    "err.validation.min_items": "Too few items provided.",
    "err.validation.max_items": "Too many items provided.",
    "err.validation.min_value": "Value is below the minimum allowed.",
    "err.validation.tenant_mismatch": "Tenant context mismatch.",

    "err.iam.unauthenticated": "Authentication is required.",
    "err.iam.permission_denied": "You do not have permission to perform this action.",
    "err.iam.invalid_credentials": "Invalid email or password.",
    "err.iam.account_inactive": "Your account is inactive.",
    "err.iam.tenant_access_denied": "You do not have access to this tenant.",
    "err.iam.tenant_suspended": "This tenant is currently suspended.",
    "err.iam.invalid_refresh_token": "Session refresh token is invalid or expired.",
    "err.iam.token_expired": "Authentication token has expired.",
    "err.iam.csrf_invalid": "Security token validation failed. Please refresh and try again.",
    "err.iam.org_unit_not_found": "Organization unit was not found.",

    "err.resource.not_found": "The requested resource was not found.",
    "err.resource.already_exists": "The resource already exists.",
    "err.tenant.not_found": "Tenant was not found.",
    "err.file.not_found": "The requested file was not found.",
    "err.concurrency.version_conflict":
      "Data has been updated by another user. Reload the latest version.",
    "err.integrity.reference_in_use":
      "{target_entity} cannot be deleted because it is referenced by {count, plural, one {# other record} other {# other records}}.",
    "err.workflow.invalid_transition": "The requested state transition is not allowed.",
    "err.resiliency.rate_limited": "Too many requests. Please try again later.",
    "err.resiliency.unavailable": "Service is temporarily unavailable. Please try again.",
    "err.system.internal": "An internal error occurred.",
    "err.storage.invalid_object_key": "Invalid storage object key.",

    "err.user.email_exists": "An account with this email already exists.",
    "err.tenant.slug_exists": "This tenant slug is already in use.",
    "err.org_unit.code_exists": "This organization unit code already exists.",
    "err.group.code_exists": "This group code already exists.",
    "err.membership.already_exists": "User is already a member of this tenant.",
    "err.role.code_exists": "This role code already exists.",
    "err.cedar_policy.policy_id_exists": "This policy ID already exists.",
    "err.service_account.name_exists": "This service account name already exists.",
    "err.outbox.duplicate_idempotency_key": "Duplicate idempotency key.",
    "err.file.object_key_exists": "This file object key already exists.",
    "err.ticket.duplicate_number": "Duplicate ticket number.",

    "err.query.duplicate_sort_field": "Duplicate sort field specified.",
    "err.query.invalid_cursor": "Invalid pagination cursor.",
    "err.query.invalid_filter_field": "Filter field is not allowed.",
    "err.query.invalid_filter_value": "Invalid filter value.",
    "err.query.invalid_operator": "Invalid filter operator.",
    "err.query.invalid_sort_direction": "Invalid sort direction.",
    "err.query.invalid_sort_field": "Sort field is not allowed.",
    "err.query.search_not_supported": "Search is not supported on this resource.",
    "err.query.unsupported_operator": "Unsupported filter operator.",

    // App Shell & UI Kit labels
    "shell.powered_by": "Powered by Yggdrasil",
    "shell.workspace_selection": "Workspace Selection",
    "shell.select_tenant_branch": "Select Organization & Branch",
    "shell.select_tenant_subtitle": "Choose an organization and branch to continue",
    "shell.switch_tenant": "Switch organization / branch",
    "shell.collapse_sidebar": "Collapse sidebar",
    "shell.expand_sidebar": "Expand sidebar",
    "shell.navigation": "Navigation",
    "shell.sync.online": "Synced",
    "shell.sync.syncing": "Syncing",
    "shell.sync.offline": "Offline",
    "shell.sync.stale": "Cached",
    "shell.theme.toggle": "Toggle color theme",
    "shell.theme.light": "Light theme",
    "shell.theme.dark": "Dark theme",
    "shell.locale.switch": "Switch language",
    "shell.user.sign_out": "Sign out",
    "shell.user.switch_workspace": "Switch workspace",
    "shell.version_conflict.title": "Version Conflict",
    "shell.version_conflict.description":
      "Data has been updated by another user. Reload the latest version to continue.",
    "shell.version_conflict.reload": "Reload latest",
    "shell.version_conflict.dismiss": "Dismiss",
    "shell.force_update.title": "Client Update Required",
    "shell.force_update.description":
      "A newer version of Yggdrasil is required ({minVersion}). Please reload your browser.",

    "auth.login.title": "Sign in to Yggdrasil Engine",
    "auth.login.subtitle": "Enter your credentials to access your workspace",
    "auth.login.email": "Email",
    "auth.login.email_placeholder": "you@company.com",
    "auth.login.password": "Password",
    "auth.login.password_show": "Show password",
    "auth.login.password_hide": "Hide password",
    "auth.login.tenant_slug": "Organization slug (optional)",
    "auth.login.tenant_slug_placeholder": "e.g. nusantara-retail",
    "auth.login.submit": "Sign In",
    "auth.login.submitting": "Signing in...",
    "auth.login.security_note": "Protected by encrypted session",
    "auth.select_tenant.no_memberships": "No active organization memberships were found for your account.",
    "auth.select_tenant.continue": "Open workspace",
    "auth.select_tenant.org_unit_optional": "Branch / Org Unit ID (optional)",

    "ui.action.save": "Save",
    "ui.action.cancel": "Cancel",
    "ui.action.close": "Close",
    "ui.action.retry": "Retry",
    "ui.action.dismiss": "Dismiss",
    "ui.action.copy": "Copy",
    "ui.action.copied": "Copied",
    "ui.action.reload": "Reload",
    "ui.action.back_home": "Back to Home",
    "ui.action.open_detail": "Open Detail",
    "ui.action.edit": "Edit",
    "ui.action.delete": "Delete",
    "ui.action.print": "Print",
    "ui.action.export_csv": "Export CSV",
    "ui.readonly": "READONLY",
    "ui.empty.default_title": "No data available",
    "ui.dropzone.prompt": "Drag & drop files here, or browse",
    "ui.view.builtin_fallback":
      'Built-in component "{key}" is not registered in this client bundle. Showing schema fallback.',
    "ui.view.no_route": "No matching view found for this route.",
  },
  "id-ID": {
    "err.validation.failed": "Validasi gagal ({count} kesalahan).",
    "err.validation.required": "Kolom {field} wajib diisi.",
    "err.validation.min_len": "Kolom {field} terlalu pendek.",
    "err.validation.max_len": "Kolom {field} terlalu panjang.",
    "err.validation.string.min_len": "Kolom {field} terlalu pendek.",
    "err.validation.string.max_len": "Kolom {field} terlalu panjang.",
    "err.validation.string.email": "Kolom {field} harus berupa alamat email yang valid.",
    "err.validation.string.pattern": "Kolom {field} tidak sesuai format yang diminta.",
    "err.validation.string.uuid": "Kolom {field} harus berupa UUID yang valid.",
    "err.validation.invalid_decimal": "Kolom {field} harus berupa angka desimal yang valid.",
    "err.validation.division_by_zero": "Pembagian dengan nol tidak diizinkan.",
    "err.validation.precision_exceeded":
      "Nominal melebihi batas desimal ({scale}) untuk mata uang {currency}.",
    "err.validation.out_of_range": "Nilai berada di luar rentang yang didukung.",
    "err.validation.unsupported_currency": "Mata uang {currency} tidak didukung.",
    "err.validation.invalid_timestamp": "Format waktu tidak valid.",
    "err.validation.invalid_timezone": "Zona waktu IANA tidak valid.",
    "err.validation.invalid_trace_id": "ID pelacakan tidak valid.",
    "err.validation.invalid_version": "Nomor versi tidak valid.",
    "err.validation.min_items": "Jumlah item terlalu sedikit.",
    "err.validation.max_items": "Jumlah item terlalu banyak.",
    "err.validation.min_value": "Nilai kurang dari batas minimum.",
    "err.validation.tenant_mismatch": "Konteks tenant tidak cocok.",

    "err.iam.unauthenticated": "Autentikasi diperlukan.",
    "err.iam.permission_denied": "Anda tidak memiliki izin untuk melakukan aksi ini.",
    "err.iam.invalid_credentials": "Email atau kata sandi tidak valid.",
    "err.iam.account_inactive": "Akun Anda tidak aktif.",
    "err.iam.tenant_access_denied": "Anda tidak memiliki akses ke tenant ini.",
    "err.iam.tenant_suspended": "Tenant ini sedang dinonaktifkan.",
    "err.iam.invalid_refresh_token": "Token refresh sesi tidak valid atau kedaluwarsa.",
    "err.iam.token_expired": "Token autentikasi sudah kedaluwarsa.",
    "err.iam.csrf_invalid": "Validasi token keamanan gagal. Silakan muat ulang halaman.",
    "err.iam.org_unit_not_found": "Unit organisasi tidak ditemukan.",

    "err.resource.not_found": "Data yang diminta tidak ditemukan.",
    "err.resource.already_exists": "Data sudah terdaftar.",
    "err.tenant.not_found": "Tenant tidak ditemukan.",
    "err.file.not_found": "File yang diminta tidak ditemukan.",
    "err.concurrency.version_conflict":
      "Data telah diperbarui pengguna lain. Muat ulang data terbaru.",
    "err.integrity.reference_in_use":
      "{target_entity} tidak dapat dihapus karena masih direferensikan oleh {count, plural, other {# entitas lain}}.",
    "err.workflow.invalid_transition": "Perubahan status tidak diizinkan.",
    "err.resiliency.rate_limited": "Terlalu banyak permintaan. Silakan coba lagi nanti.",
    "err.resiliency.unavailable": "Layanan sedang tidak tersedia. Silakan coba lagi.",
    "err.system.internal": "Terjadi kesalahan internal pada sistem.",
    "err.storage.invalid_object_key": "Kunci objek penyimpanan tidak valid.",

    "err.user.email_exists": "Email ini sudah terdaftar.",
    "err.tenant.slug_exists": "Slug tenant ini sudah digunakan.",
    "err.org_unit.code_exists": "Kode unit organisasi ini sudah ada.",
    "err.group.code_exists": "Kode grup ini sudah ada.",
    "err.membership.already_exists": "Pengguna sudah menjadi anggota tenant ini.",
    "err.role.code_exists": "Kode peran ini sudah ada.",
    "err.cedar_policy.policy_id_exists": "ID kebijakan ini sudah ada.",
    "err.service_account.name_exists": "Nama akun layanan ini sudah ada.",
    "err.outbox.duplicate_idempotency_key": "Kunci idempotensi duplikat.",
    "err.file.object_key_exists": "Kunci objek file ini sudah ada.",
    "err.ticket.duplicate_number": "Nomor tiket duplikat.",

    "err.query.duplicate_sort_field": "Kolom pengurutan duplikat.",
    "err.query.invalid_cursor": "Kursor paginasi tidak valid.",
    "err.query.invalid_filter_field": "Kolom filter tidak diizinkan.",
    "err.query.invalid_filter_value": "Nilai filter tidak valid.",
    "err.query.invalid_operator": "Operator filter tidak valid.",
    "err.query.invalid_sort_direction": "Arah pengurutan tidak valid.",
    "err.query.invalid_sort_field": "Kolom pengurutan tidak diizinkan.",
    "err.query.search_not_supported": "Pencarian tidak didukung pada entitas ini.",
    "err.query.unsupported_operator": "Operator filter tidak didukung.",

    "shell.powered_by": "Ditenagai oleh Yggdrasil",
    "shell.workspace_selection": "Pemilihan Ruang Kerja",
    "shell.select_tenant_branch": "Pilih Organisasi & Cabang",
    "shell.select_tenant_subtitle": "Pilih organisasi dan cabang untuk melanjutkan",
    "shell.switch_tenant": "Ganti organisasi / cabang",
    "shell.collapse_sidebar": "Ciutkan bilah samping",
    "shell.expand_sidebar": "Bentangkan bilah samping",
    "shell.navigation": "Navigasi",
    "shell.sync.online": "Tersinkron",
    "shell.sync.syncing": "Menyinkronkan",
    "shell.sync.offline": "Luring",
    "shell.sync.stale": "Tembolok",
    "shell.theme.toggle": "Ganti tema warna",
    "shell.theme.light": "Tema terang",
    "shell.theme.dark": "Tema gelap",
    "shell.locale.switch": "Ganti bahasa",
    "shell.user.sign_out": "Keluar",
    "shell.user.switch_workspace": "Ganti ruang kerja",
    "shell.version_conflict.title": "Konflik Versi Data",
    "shell.version_conflict.description":
      "Data telah diperbarui pengguna lain. Muat ulang data terbaru untuk melanjutkan.",
    "shell.version_conflict.reload": "Muat ulang data",
    "shell.version_conflict.dismiss": "Tutup",
    "shell.force_update.title": "Pembaruan Klien Diperlukan",
    "shell.force_update.description":
      "Versi Yggdrasil yang lebih baru diperlukan ({minVersion}). Silakan muat ulang peramban.",

    "auth.login.title": "Masuk ke Yggdrasil Engine",
    "auth.login.subtitle": "Masukkan kredensial Anda untuk mengakses ruang kerja",
    "auth.login.email": "Email",
    "auth.login.email_placeholder": "anda@perusahaan.co.id",
    "auth.login.password": "Kata Sandi",
    "auth.login.password_show": "Tampilkan kata sandi",
    "auth.login.password_hide": "Sembunyikan kata sandi",
    "auth.login.tenant_slug": "Slug organisasi (opsional)",
    "auth.login.tenant_slug_placeholder": "mis. nusantara-retail",
    "auth.login.submit": "Masuk",
    "auth.login.submitting": "Sedang masuk...",
    "auth.login.security_note": "Dilindungi sesi terenkripsi",
    "auth.select_tenant.no_memberships":
      "Tidak ditemukan keanggotaan organisasi aktif untuk akun Anda.",
    "auth.select_tenant.continue": "Buka ruang kerja",
    "auth.select_tenant.org_unit_optional": "ID Cabang / Unit Organisasi (opsional)",

    "ui.action.save": "Simpan",
    "ui.action.cancel": "Batal",
    "ui.action.close": "Tutup",
    "ui.action.retry": "Coba Lagi",
    "ui.action.dismiss": "Tutup",
    "ui.action.copy": "Salin",
    "ui.action.copied": "Tersalin",
    "ui.action.reload": "Muat Ulang",
    "ui.action.back_home": "Kembali ke Beranda",
    "ui.action.open_detail": "Buka Detail",
    "ui.action.edit": "Ubah",
    "ui.action.delete": "Hapus",
    "ui.action.print": "Cetak",
    "ui.action.export_csv": "Ekspor CSV",
    "ui.readonly": "BACA SAJA",
    "ui.empty.default_title": "Tidak ada data",
    "ui.dropzone.prompt": "Seret & lepas file di sini, atau pilih dari perangkat",
    "ui.view.builtin_fallback":
      'Komponen bawaan "{key}" tidak terdaftar di bundel klien ini. Menampilkan tampilan skema cadangan.',
    "ui.view.no_route": "Tampilan untuk rute ini tidak ditemukan.",
  },
};

let activeLocale: string = readInitialLocale();

function readInitialLocale(): string {
  if (typeof window !== "undefined") {
    try {
      const saved = window.localStorage?.getItem(LOCALE_STORAGE_KEY);
      if (saved && saved.trim()) {
        return normalizeTag(saved);
      }
    } catch {
      // Ignore storage access restriction
    }
  }
  return DEFAULT_LOCALE;
}

function normalizeTag(tag: string): string {
  const parts = tag
    .trim()
    .replaceAll("_", "-")
    .split("-")
    .map((p) => p.trim())
    .filter(Boolean);
  if (parts.length === 0) return "";
  if (parts.length === 1) return parts[0].toLowerCase();
  return `${parts[0].toLowerCase()}-${parts[1].toUpperCase()}`;
}

export function getActiveLocale(): string {
  return activeLocale;
}

export function setActiveLocale(localeTag: string): void {
  const norm = normalizeTag(localeTag);
  if (!norm) return;
  activeLocale = norm.startsWith("id") ? "id-ID" : "en-US";
  if (typeof window !== "undefined") {
    try {
      window.localStorage?.setItem(LOCALE_STORAGE_KEY, activeLocale);
    } catch {
      // Ignore storage restriction
    }
  }
  if (typeof document !== "undefined" && document.documentElement) {
    document.documentElement.lang = activeLocale.startsWith("id") ? "id" : "en";
  }
}

export function registerMessages(localeTag: string, entries: Record<string, string>): void {
  const key = normalizeTag(localeTag).toLowerCase();
  if (!key) return;
  if (!DEFAULT_MESSAGES[key]) {
    DEFAULT_MESSAGES[key] = {};
  }
  Object.assign(DEFAULT_MESSAGES[key], entries);
}

function localeFallbackChain(localeTag: string): string[] {
  const clean = normalizeTag(localeTag);
  const seen = new Set<string>();
  const chain: string[] = [];
  const add = (candidate: string) => {
    const low = candidate.toLowerCase();
    if (!low || seen.has(low)) return;
    seen.add(low);
    chain.push(candidate);
  };

  if (clean) {
    const parts = clean.split("-");
    for (let i = parts.length; i >= 1; i--) {
      add(parts.slice(0, i).join("-"));
    }
  }
  add("en-US");
  add("en");
  return chain;
}

function lookupTemplate(localeTag: string, key: string): { template: string; resolvedLocale: string } | null {
  const chain = localeFallbackChain(localeTag);
  for (const tag of chain) {
    const exactBucket = DEFAULT_MESSAGES[tag] ?? DEFAULT_MESSAGES[tag.toLowerCase()];
    if (exactBucket && key in exactBucket) {
      return { template: exactBucket[key], resolvedLocale: tag };
    }
    const matchingKey = Object.keys(DEFAULT_MESSAGES).find(
      (k) => k.toLowerCase() === tag.toLowerCase(),
    );
    if (matchingKey && key in DEFAULT_MESSAGES[matchingKey]) {
      return { template: DEFAULT_MESSAGES[matchingKey][key], resolvedLocale: matchingKey };
    }
  }
  return null;
}

function isICUSpecial(ch: string): boolean {
  return ch === "{" || ch === "}" || ch === "#" || ch === "|";
}

function findMatchingBrace(str: string, openIdx: number): number {
  let depth = 0;
  let inQuote = false;
  for (let i = openIdx; i < str.length; i++) {
    const ch = str[i];
    if (ch === "'") {
      if (i + 1 < str.length && str[i + 1] === "'") {
        i++;
        continue;
      }
      if (inQuote) {
        inQuote = false;
        continue;
      }
      if (i + 1 < str.length && isICUSpecial(str[i + 1])) {
        inQuote = true;
        continue;
      }
      continue;
    }
    if (inQuote) continue;
    if (ch === "{") {
      depth++;
    } else if (ch === "}") {
      depth--;
      if (depth === 0) return i;
    }
  }
  return -1;
}

function parsePluralOptions(text: string): Record<string, string> {
  const out: Record<string, string> = {};
  let i = 0;
  while (i < text.length) {
    while (i < text.length && /\s/.test(text[i])) i++;
    if (i >= text.length) break;
    const keyStart = i;
    while (i < text.length && !/\s/.test(text[i]) && text[i] !== "{") i++;
    const optKey = text.slice(keyStart, i).trim();
    while (i < text.length && /\s/.test(text[i])) i++;
    if (i >= text.length || text[i] !== "{") break;
    const end = findMatchingBrace(text, i);
    if (end < 0) break;
    out[optKey] = text.slice(i + 1, end);
    i = end + 1;
  }
  return out;
}

function pluralCategory(localeTag: string, n: number): "one" | "other" {
  const lang = localeTag.toLowerCase().split("-")[0];
  if (lang === "id" || lang === "ja" || lang === "ko" || lang === "zh" || lang === "vi" || lang === "th") {
    return "other";
  }
  return n === 1 ? "one" : "other";
}

function evalICUBlock(
  inner: string,
  localeTag: string,
  params: Record<string, string | number>,
): string {
  const comma1 = inner.indexOf(",");
  if (comma1 < 0) {
    const name = inner.trim();
    if (name in params && params[name] !== undefined) {
      return String(params[name]);
    }
    return `{${inner}}`;
  }

  const varName = inner.slice(0, comma1).trim();
  const rest = inner.slice(comma1 + 1);
  const comma2 = rest.indexOf(",");
  if (comma2 < 0) {
    if (varName in params && params[varName] !== undefined) {
      return String(params[varName]);
    }
    return `{${inner}}`;
  }

  const argType = rest.slice(0, comma2).trim();
  const casesText = rest.slice(comma2 + 1);
  if (argType !== "plural") {
    if (varName in params && params[varName] !== undefined) {
      return String(params[varName]);
    }
    return `{${inner}}`;
  }

  const options = parsePluralOptions(casesText);
  if (Object.keys(options).length === 0) {
    return `{${inner}}`;
  }

  const rawVal = params[varName];
  const poundStr = rawVal !== undefined ? String(rawVal) : "";
  const numVal = typeof rawVal === "number" ? rawVal : Number(rawVal);
  const isNum = rawVal !== undefined && rawVal !== "" && Number.isFinite(numVal);

  if (isNum && Number.isInteger(numVal)) {
    const exactKey = `=${numVal}`;
    if (exactKey in options) {
      return formatICUMessage(options[exactKey], localeTag, params, poundStr);
    }
  }

  if (isNum) {
    const cat = pluralCategory(localeTag, numVal);
    if (cat in options) {
      return formatICUMessage(options[cat], localeTag, params, poundStr);
    }
  }

  if ("other" in options) {
    return formatICUMessage(options.other, localeTag, params, poundStr);
  }
  return `{${inner}}`;
}

function formatICUMessage(
  tmpl: string,
  localeTag: string,
  params: Record<string, string | number>,
  poundValue = "",
): string {
  let out = "";
  let inQuote = false;
  let i = 0;

  while (i < tmpl.length) {
    const ch = tmpl[i];
    if (ch === "'") {
      if (i + 1 < tmpl.length && tmpl[i + 1] === "'") {
        out += "'";
        i += 2;
        continue;
      }
      if (inQuote) {
        inQuote = false;
        i++;
        continue;
      }
      if (i + 1 < tmpl.length && isICUSpecial(tmpl[i + 1])) {
        inQuote = true;
        i++;
        continue;
      }
      out += "'";
      i++;
      continue;
    }
    if (inQuote) {
      out += ch;
      i++;
      continue;
    }
    if (ch === "#" && poundValue !== "") {
      out += poundValue;
      i++;
      continue;
    }
    if (ch !== "{") {
      out += ch;
      i++;
      continue;
    }

    const end = findMatchingBrace(tmpl, i);
    if (end < 0) {
      out += tmpl.slice(i);
      break;
    }
    const inner = tmpl.slice(i + 1, end);
    out += evalICUBlock(inner, localeTag, params);
    i = end + 1;
  }

  return out;
}

/**
 * Translates an i18n key using ICU MessageFormat (`{param}`, `{count, plural, ...}`)
 * across `id-ID` and `en-US` with BCP-47 fallback and safe fallback string handling.
 */
export function translate(
  key: string,
  params: Record<string, string | number> = {},
  fallback?: string,
  localeTag?: string,
): string {
  if (!key) {
    return fallback ?? "";
  }
  const targetLocale = localeTag || activeLocale;
  const found = lookupTemplate(targetLocale, key);
  if (!found) {
    const fb = fallback !== undefined && fallback !== "" ? fallback : key;
    return formatICUMessage(fb, targetLocale, params);
  }
  return formatICUMessage(found.template, found.resolvedLocale, params);
}
