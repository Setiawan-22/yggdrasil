import { describe, expect, it } from "vitest";
import { filterAutocompleteOptions, splitHighlightMatch, type AutocompleteOption } from "./autocomplete-utils";

const SAMPLE_ITEMS: AutocompleteOption[] = [
  { value: "1", code: "BRG-001", label: "Baut M8 Baja", description: "Rak A1" },
  { value: "2", code: "BRG-002", label: "Mur M8 Stainless", description: "Rak A2" },
  { value: "3", code: "KBL-010", label: "Kabel UTP Cat6", description: "Gudang B" },
];

describe("filterAutocompleteOptions", () => {
  it("returns all options when query is blank", () => {
    expect(filterAutocompleteOptions(SAMPLE_ITEMS, "   ")).toHaveLength(3);
  });

  it("matches by code, label, or description case-insensitively", () => {
    expect(filterAutocompleteOptions(SAMPLE_ITEMS, "brg-002").map((x) => x.value)).toEqual(["2"]);
    expect(filterAutocompleteOptions(SAMPLE_ITEMS, "baja").map((x) => x.value)).toEqual(["1"]);
    expect(filterAutocompleteOptions(SAMPLE_ITEMS, "gudang b").map((x) => x.value)).toEqual(["3"]);
  });

  it("returns empty array when no item matches", () => {
    expect(filterAutocompleteOptions(SAMPLE_ITEMS, "XYZ-999")).toEqual([]);
  });
});

describe("splitHighlightMatch", () => {
  it("splits text into non-matching and matching segments without regex pitfalls", () => {
    expect(splitHighlightMatch("Baut (M8) Baja", "(m8)")).toEqual([
      { text: "Baut ", match: false },
      { text: "(M8)", match: true },
      { text: " Baja", match: false },
    ]);
  });

  it("highlights multiple occurrences", () => {
    expect(splitHighlightMatch("BRG-001-BRG", "brg")).toEqual([
      { text: "BRG", match: true },
      { text: "-001-", match: false },
      { text: "BRG", match: true },
    ]);
  });

  it("returns single unhighlighted segment when query is empty", () => {
    expect(splitHighlightMatch("Kabel UTP", "")).toEqual([{ text: "Kabel UTP", match: false }]);
  });
});
