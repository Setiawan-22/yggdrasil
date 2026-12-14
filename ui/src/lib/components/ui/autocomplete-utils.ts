export interface AutocompleteOption {
  value: string;
  label: string;
  code?: string;
  description?: string;
  disabled?: boolean;
}

export interface HighlightSegment {
  text: string;
  match: boolean;
}

export function filterAutocompleteOptions(
  options: readonly AutocompleteOption[],
  query: string,
): AutocompleteOption[] {
  const q = query.trim().toLowerCase();
  if (!q) {
    return [...options];
  }
  return options.filter((opt) => {
    if (opt.label.toLowerCase().includes(q)) return true;
    if (opt.code && opt.code.toLowerCase().includes(q)) return true;
    if (opt.description && opt.description.toLowerCase().includes(q)) return true;
    return false;
  });
}

export function splitHighlightMatch(text: string, query: string): HighlightSegment[] {
  const q = query.trim().toLowerCase();
  if (!text || !q) {
    return text ? [{ text, match: false }] : [];
  }

  const lower = text.toLowerCase();
  const segments: HighlightSegment[] = [];
  let cursor = 0;

  while (cursor < text.length) {
    const idx = lower.indexOf(q, cursor);
    if (idx === -1) {
      segments.push({ text: text.slice(cursor), match: false });
      break;
    }
    if (idx > cursor) {
      segments.push({ text: text.slice(cursor, idx), match: false });
    }
    segments.push({ text: text.slice(idx, idx + q.length), match: true });
    cursor = idx + q.length;
  }

  return segments;
}
