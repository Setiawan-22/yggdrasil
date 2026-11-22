import type { Component } from "svelte";

export type LazyComponentLoader = () => Promise<{ default: Component<any> }>;

export const builtinRegistry: Record<string, LazyComponentLoader> = {};

/**
 * Loads a built-in Svelte component lazily from `builtinRegistry`, returning `null`
 * safely when the key is absent or dynamic import rejects.
 */
export async function loadBuiltinComponent(key: string): Promise<Component<any> | null> {
  const normalized = key.trim();
  if (!normalized) {
    return null;
  }
  const loader = builtinRegistry[normalized];
  if (!loader) {
    return null;
  }
  try {
    const mod = await loader();
    return mod?.default ?? null;
  } catch {
    return null;
  }
}
