import { describe, expect, it } from "vitest";
import { filterCommandItems, type CommandPaletteItem } from "./command-palette-utils";

const noop = () => {};

const SAMPLE_COMMANDS: CommandPaletteItem[] = [
  { id: "nav-tickets", label: "Tickets", group: "Navigation", subtitle: "/tickets", keywords: ["helpdesk", "issue"], run: noop },
  { id: "branch-jkt", label: "Jakarta HQ", group: "Switch Branch", subtitle: "JKT_HQ", keywords: ["cabang", "jakarta"], run: noop },
  { id: "act-theme", label: "Toggle Theme", group: "Actions", keywords: ["dark", "light", "tema"], run: noop },
];

describe("filterCommandItems", () => {
  it("returns all items when query is empty or just '>'", () => {
    expect(filterCommandItems(SAMPLE_COMMANDS, "")).toHaveLength(3);
    expect(filterCommandItems(SAMPLE_COMMANDS, ">   ")).toHaveLength(3);
  });

  it("strips leading '>' command prefix and matches label, subtitle, group, or keywords", () => {
    expect(filterCommandItems(SAMPLE_COMMANDS, "> jakarta").map((x) => x.id)).toEqual(["branch-jkt"]);
    expect(filterCommandItems(SAMPLE_COMMANDS, "tema").map((x) => x.id)).toEqual(["act-theme"]);
    expect(filterCommandItems(SAMPLE_COMMANDS, "/tickets").map((x) => x.id)).toEqual(["nav-tickets"]);
  });

  it("returns empty array when nothing matches", () => {
    expect(filterCommandItems(SAMPLE_COMMANDS, "nonexistent-xyz")).toEqual([]);
  });
});
