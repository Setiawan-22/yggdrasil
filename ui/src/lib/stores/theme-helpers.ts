export type ThemePreference = "system" | "light" | "dark";
export type ResolvedTheme = "light" | "dark";

export const THEME_STORAGE_KEY = "ygg-color-scheme";

const SAFE_TOKEN_KEY_RE = /^--ygg-[a-z0-9-]+$/;
const FORBIDDEN_TOKEN_VALUE_RE =
  /(;|[{}]|url\s*\(|expression\s*\(|javascript:|@import|data:|<\/|[\r\n\0])/i;

const appliedTenantTokens = new Set<string>();

export function readStoredThemePreference(): ThemePreference {
  if (typeof window === "undefined") return "system";
  try {
    const raw = window.localStorage?.getItem(THEME_STORAGE_KEY);
    if (raw === "light" || raw === "dark") {
      return raw;
    }
  } catch {
    // Ignore restricted storage access
  }
  return "system";
}

export function queryOsPrefersDark(): boolean {
  if (typeof window === "undefined" || typeof window.matchMedia !== "function") {
    return false;
  }
  return window.matchMedia("(prefers-color-scheme: dark)").matches;
}

export function resolveTheme(mode: ThemePreference, osPrefersDark: boolean): ResolvedTheme {
  return mode === "system" ? (osPrefersDark ? "dark" : "light") : mode;
}

/**
 * 2-state dark-mode toggle transition: picks the opposite of the currently resolved
 * scheme and reverts to `system` when that target matches the OS preference.
 */
export function computeNextToggleMode(
  resolved: ResolvedTheme,
  osPrefersDark: boolean,
): ThemePreference {
  const target: ResolvedTheme = resolved === "dark" ? "light" : "dark";
  const osScheme: ResolvedTheme = osPrefersDark ? "dark" : "light";
  return target === osScheme ? "system" : target;
}

export function persistThemePreference(next: ThemePreference): void {
  if (typeof window === "undefined") return;
  try {
    if (next === "system") {
      window.localStorage?.removeItem(THEME_STORAGE_KEY);
    } else {
      window.localStorage?.setItem(THEME_STORAGE_KEY, next);
    }
  } catch {
    // Ignore restricted storage access
  }
}

export function syncThemeDom(mode: ThemePreference, resolved: ResolvedTheme): void {
  if (typeof document === "undefined") return;
  if (document.documentElement) {
    document.documentElement.dataset.theme = resolved;
  }
  const meta = document.querySelector<HTMLMetaElement>('meta[name="color-scheme"]');
  if (meta) {
    meta.setAttribute("content", mode === "system" ? "light dark" : mode);
  }
}

/**
 * Validates that a white-label theme token key is strictly `--ygg-*` and its value
 * contains no CSS/XSS injection primitives (`;`, `{`, `}`, `url(`, `expression(`, `javascript:`, `@import`).
 */
export function isSafeThemeTokenEntry(key: string, value: string): boolean {
  if (typeof key !== "string" || typeof value !== "string") return false;
  if (!SAFE_TOKEN_KEY_RE.test(key)) return false;
  const trimmed = value.trim();
  if (!trimmed || trimmed.length > 256) return false;
  if (FORBIDDEN_TOKEN_VALUE_RE.test(trimmed)) return false;
  return true;
}

/**
 * Removes any previously injected tenant `--ygg-*` inline CSS variable overrides.
 */
export function clearTenantThemeTokens(): void {
  if (typeof document !== "undefined" && document.documentElement) {
    const style = document.documentElement.style;
    for (const key of appliedTenantTokens) {
      style.removeProperty(key);
    }
  }
  appliedTenantTokens.clear();
}

/**
 * Clears prior tenant overrides and applies only strictly validated `--ygg-*` CSS tokens.
 */
export function applyTenantThemeTokens(tokens?: Record<string, string> | null): void {
  clearTenantThemeTokens();
  if (!tokens || typeof document === "undefined" || !document.documentElement) {
    return;
  }
  const style = document.documentElement.style;
  for (const [key, rawValue] of Object.entries(tokens)) {
    if (!isSafeThemeTokenEntry(key, rawValue)) {
      continue;
    }
    const cleanVal = rawValue.trim();
    style.setProperty(key, cleanVal);
    appliedTenantTokens.add(key);
  }
}
