import {
  computeNextToggleMode,
  persistThemePreference,
  queryOsPrefersDark,
  readStoredThemePreference,
  resolveTheme,
  syncThemeDom,
  THEME_STORAGE_KEY,
  type ResolvedTheme,
  type ThemePreference,
} from "./theme-helpers";

export { THEME_STORAGE_KEY, type ResolvedTheme, type ThemePreference };

class ThemeStore {
  mode = $state<ThemePreference>(readStoredThemePreference());
  osPrefersDark = $state<boolean>(queryOsPrefersDark());
  resolved = $derived<ResolvedTheme>(resolveTheme(this.mode, this.osPrefersDark));

  syncDom(): void {
    syncThemeDom(this.mode, this.resolved);
  }

  /**
   * Explicitly sets the theme preference (`system` | `light` | `dark`),
   * removing `ygg-color-scheme` from localStorage when reverting to `system`.
   */
  setTheme(next: ThemePreference): void {
    this.mode = next;
    persistThemePreference(next);
    this.syncDom();
  }

  /**
   * 2-state toggle between the opposite of the currently active color scheme and `system`.
   * Reverts to `system` (removing `ygg-color-scheme`) when toggling back toward the OS preference.
   */
  toggle(): void {
    this.setTheme(computeNextToggleMode(this.resolved, this.osPrefersDark));
  }

  /**
   * Synchronizes state with DOM, OS color-scheme media query, and cross-tab storage events.
   * Never deletes an existing user override when the OS preference changes.
   */
  init(): () => void {
    this.mode = readStoredThemePreference();
    this.osPrefersDark = queryOsPrefersDark();
    this.syncDom();

    if (typeof window === "undefined") {
      return () => {};
    }

    const mql =
      typeof window.matchMedia === "function"
        ? window.matchMedia("(prefers-color-scheme: dark)")
        : null;

    const onMediaChange = (e: MediaQueryListEvent) => {
      this.osPrefersDark = e.matches;
      this.syncDom();
    };

    const onStorage = (e: StorageEvent) => {
      if (e.key === null || e.key === THEME_STORAGE_KEY) {
        this.mode = readStoredThemePreference();
        this.syncDom();
      }
    };

    mql?.addEventListener?.("change", onMediaChange);
    window.addEventListener("storage", onStorage);

    return () => {
      mql?.removeEventListener?.("change", onMediaChange);
      window.removeEventListener("storage", onStorage);
    };
  }
}

export const themeStore = new ThemeStore();
