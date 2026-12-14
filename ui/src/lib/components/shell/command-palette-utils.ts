export interface CommandPaletteItem {
  id: string;
  label: string;
  group: string;
  subtitle?: string;
  icon?: string;
  keywords?: string[];
  shortcut?: string;
  run: () => void | Promise<void>;
}

export function filterCommandItems(
  items: readonly CommandPaletteItem[],
  rawQuery: string,
): CommandPaletteItem[] {
  const cleaned = rawQuery.trim().replace(/^>\s*/, "").toLowerCase();
  if (!cleaned) {
    return [...items];
  }

  return items.filter((item) => {
    if (item.label.toLowerCase().includes(cleaned)) return true;
    if (item.group.toLowerCase().includes(cleaned)) return true;
    if (item.subtitle && item.subtitle.toLowerCase().includes(cleaned)) return true;
    if (item.keywords?.some((kw) => kw.toLowerCase().includes(cleaned))) return true;
    return false;
  });
}
