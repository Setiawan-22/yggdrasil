import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  applyTenantThemeTokens,
  clearTenantThemeTokens,
  computeNextToggleMode,
  isSafeThemeTokenEntry,
  persistThemePreference,
  readStoredThemePreference,
  resolveTheme,
  syncThemeDom,
  THEME_STORAGE_KEY,
} from "./theme-helpers";

describe("theme helpers & tenant CSS token injection guard", () => {
  beforeEach(() => {
    window.localStorage.clear();
    document.documentElement.removeAttribute("data-theme");
    document.documentElement.style.cssText = "";
    document.head.innerHTML = '<meta name="color-scheme" content="light dark" />';
  });

  afterEach(() => {
    vi.restoreAllMocks();
  });

  it("implements 2-state dark-mode toggle, removes ygg-color-scheme on revert to system, and syncs DOM/meta", () => {
    // OS is light, initial preference is system -> resolved light
    let osDark = false;
    let mode = readStoredThemePreference();
    expect(mode).toBe("system");
    let resolved = resolveTheme(mode, osDark);
    expect(resolved).toBe("light");
    syncThemeDom(mode, resolved);
    expect(document.documentElement.dataset.theme).toBe("light");
    expect(
      document.querySelector('meta[name="color-scheme"]')?.getAttribute("content"),
    ).toBe("light dark");

    // 1st toggle -> opposite of light is dark; persists "dark"
    mode = computeNextToggleMode(resolved, osDark);
    expect(mode).toBe("dark");
    persistThemePreference(mode);
    resolved = resolveTheme(mode, osDark);
    syncThemeDom(mode, resolved);
    expect(window.localStorage.getItem(THEME_STORAGE_KEY)).toBe("dark");
    expect(document.documentElement.dataset.theme).toBe("dark");
    expect(
      document.querySelector('meta[name="color-scheme"]')?.getAttribute("content"),
    ).toBe("dark");

    // Toggle again while OS is still light -> target is light (matches OS) -> reverts to "system" and removes storage key
    mode = computeNextToggleMode(resolved, osDark);
    expect(mode).toBe("system");
    persistThemePreference(mode);
    resolved = resolveTheme(mode, osDark);
    syncThemeDom(mode, resolved);
    expect(window.localStorage.getItem(THEME_STORAGE_KEY)).toBeNull();
    expect(
      document.querySelector('meta[name="color-scheme"]')?.getAttribute("content"),
    ).toBe("light dark");

    // Suppose user explicitly sets light, then OS switches to dark -> preference stays "light"
    persistThemePreference("light");
    osDark = true;
    expect(readStoredThemePreference()).toBe("light");
    // Next toggle from light while OS is dark reverts to "system" (removing override)
    expect(computeNextToggleMode("light", osDark)).toBe("system");
  });

  it("validates tenant theme tokens strictly and clears old overrides on switch", () => {
    expect(isSafeThemeTokenEntry("--ygg-primary", "oklch(0.55 0.14 150)")).toBe(true);
    expect(isSafeThemeTokenEntry("--other-var", "red")).toBe(false);
    expect(isSafeThemeTokenEntry("--ygg-PRIMARY", "blue")).toBe(false);
    expect(isSafeThemeTokenEntry("--ygg-bg", "red; background-image: url(evil)")).toBe(false);
    expect(isSafeThemeTokenEntry("--ygg-bg", "url(https://evil.example/x)")).toBe(false);
    expect(isSafeThemeTokenEntry("--ygg-bg", "expression(alert(1))")).toBe(false);
    expect(isSafeThemeTokenEntry("--ygg-bg", "javascript:alert(1)")).toBe(false);
    expect(isSafeThemeTokenEntry("--ygg-bg", "@import 'evil.css'")).toBe(false);
    expect(isSafeThemeTokenEntry("--ygg-bg", "a } body { display: none")).toBe(false);

    applyTenantThemeTokens({
      "--ygg-primary": "indigo",
      "--ygg-surface": "canvas",
      "--evil-key": "red",
      "--ygg-bg": "url(https://attacker.tld/leak)",
    });

    expect(document.documentElement.style.getPropertyValue("--ygg-primary")).toBe("indigo");
    expect(document.documentElement.style.getPropertyValue("--ygg-surface")).toBe("canvas");
    expect(document.documentElement.style.getPropertyValue("--evil-key")).toBe("");
    expect(document.documentElement.style.getPropertyValue("--ygg-bg")).toBe("");

    // Switching tenants clears old overrides before applying new ones
    applyTenantThemeTokens({
      "--ygg-primary": "teal",
    });
    expect(document.documentElement.style.getPropertyValue("--ygg-primary")).toBe("teal");
    expect(document.documentElement.style.getPropertyValue("--ygg-surface")).toBe("");

    clearTenantThemeTokens();
    expect(document.documentElement.style.getPropertyValue("--ygg-primary")).toBe("");
  });
});
