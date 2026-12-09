import { describe, expect, it } from "vitest";
import {
  createDefaultDefinition,
  parseReportDefinition,
  resolvePaperDimensions,
  serializeReportDefinition,
  snapValueMM,
} from "./report-schema";

describe("report-schema helpers", () => {
  it("resolves A4, Letter, Thermal80mm, and landscape dimensions", () => {
    expect(resolvePaperDimensions("A4", "portrait")).toEqual({ widthMM: 210, heightMM: 297 });
    expect(resolvePaperDimensions("A4", "landscape")).toEqual({ widthMM: 297, heightMM: 210 });
    expect(resolvePaperDimensions("Letter", "portrait")).toEqual({ widthMM: 215.9, heightMM: 279.4 });
    expect(resolvePaperDimensions("Thermal80mm", "portrait")).toEqual({ widthMM: 80, heightMM: 200 });
    expect(resolvePaperDimensions("Custom", "portrait", 100, 150)).toEqual({
      widthMM: 100,
      heightMM: 150,
    });
  });

  it("snaps millimeter coordinates when snap-to-grid is enabled", () => {
    expect(snapValueMM(12.4, 5, true)).toBe(10);
    expect(snapValueMM(12.6, 5, true)).toBe(15);
    expect(snapValueMM(12.64, 5, false)).toBe(12.6);
    expect(snapValueMM(Number.NaN, 5, true)).toBe(0);
  });

  it("creates a valid default A4 portrait definition", () => {
    const def = createDefaultDefinition();
    expect(def.paper_size).toBe("A4");
    expect(def.orientation).toBe("portrait");
    expect(def.unit).toBe("mm");
    expect(def.width_mm).toBe(210);
    expect(def.height_mm).toBe(297);
    expect(def.ruler?.show_ruler).toBe(true);
    expect(def.ruler?.snap_to_grid).toBe(true);
    expect(def.blocks).toEqual([]);
  });

  it("parses valid JSON and falls back cleanly on invalid or empty input", () => {
    const fallback = parseReportDefinition("");
    expect(fallback.paper_size).toBe("A4");

    const invalid = parseReportDefinition("{not-valid-json");
    expect(invalid.paper_size).toBe("A4");

    const parsed = parseReportDefinition(
      JSON.stringify({
        paper_size: "Thermal80mm",
        margins: { top: 4, right: 4, bottom: 4, left: 4 },
        blocks: [{ id: "b1", type: "text", x_mm: 5, y_mm: 5, content: "$tenant.name" }],
      }),
    );
    expect(parsed.paper_size).toBe("Thermal80mm");
    expect(parsed.width_mm).toBe(80);
    expect(parsed.height_mm).toBe(200);
    expect(parsed.blocks).toHaveLength(1);
  });

  it("serializes definition with normalized mm unit and dimensions", () => {
    const def = createDefaultDefinition();
    def.paper_size = "A4";
    def.orientation = "landscape";
    const json = serializeReportDefinition(def);
    const roundTrip = JSON.parse(json) as { unit: string; width_mm: number; height_mm: number };
    expect(roundTrip.unit).toBe("mm");
    expect(roundTrip.width_mm).toBe(297);
    expect(roundTrip.height_mm).toBe(210);
  });
});
