export type PaperSize = "A4" | "Letter" | "Thermal80mm" | "Custom";
export type Orientation = "portrait" | "landscape";
export type BlockType = "text" | "table" | "barcode" | "divider";

export interface MarginsMM {
  top: number;
  right: number;
  bottom: number;
  left: number;
}

export interface SnapGuide {
  axis: "x" | "y";
  pos_mm: number;
}

export interface RulerConfig {
  show_ruler: boolean;
  snap_to_grid: boolean;
  grid_mm?: number;
  guides?: SnapGuide[];
}

export interface TableColumn {
  key: string;
  label: string;
  width_mm?: number;
  align?: string;
}

export interface ReportBlock {
  id?: string;
  type: BlockType;
  x_mm?: number;
  y_mm?: number;
  width_mm?: number;
  height_mm?: number;
  content?: string;
  font_size_pt?: number;
  font_weight?: string;
  align?: string;
  data_source?: string;
  columns?: TableColumn[];
  barcode_format?: string;
  stroke_width_mm?: number;
}

export interface ReportBand {
  height_mm?: number;
  blocks?: ReportBlock[];
}

/**
 * Canonical TypeScript mirror of `kernel/report/definition.go` ReportDefinition.
 */
export interface ReportDefinition {
  paper_size: PaperSize;
  orientation?: Orientation;
  width_mm?: number;
  height_mm?: number;
  unit?: "mm";
  margins: MarginsMM;
  ruler?: RulerConfig;
  header?: ReportBand;
  footer?: ReportBand;
  blocks: ReportBlock[];
}

export const DEFAULT_VARIABLES: { key: string; label: string }[] = [
  { key: "$tenant.name", label: "Tenant Name" },
  { key: "$report.title", label: "Report Title" },
  { key: "$generated_at", label: "Generated At" },
  { key: "$record.number", label: "Record Number" },
  { key: "$record.status", label: "Record Status" },
  { key: "$record.total", label: "Total Amount" },
];

export function resolvePaperDimensions(
  size: PaperSize,
  orientation: Orientation = "portrait",
  customW = 210,
  customH = 297,
): { widthMM: number; heightMM: number } {
  let w = 210;
  let h = 297;
  switch (size) {
    case "A4":
      w = 210;
      h = 297;
      break;
    case "Letter":
      w = 215.9;
      h = 279.4;
      break;
    case "Thermal80mm":
      w = 80;
      h = 200;
      break;
    case "Custom":
      w = customW > 0 ? customW : 210;
      h = customH > 0 ? customH : 297;
      break;
  }
  if (orientation === "landscape") {
    return { widthMM: h, heightMM: w };
  }
  return { widthMM: w, heightMM: h };
}

export function snapValueMM(value: number, gridMM: number, enabled: boolean): number {
  const clean = Number.isFinite(value) ? value : 0;
  if (!enabled || gridMM <= 0) {
    return Math.round(clean * 10) / 10;
  }
  return Math.round((Math.round(clean / gridMM) * gridMM) * 10) / 10;
}

export function createDefaultDefinition(): ReportDefinition {
  return {
    paper_size: "A4",
    orientation: "portrait",
    width_mm: 210,
    height_mm: 297,
    unit: "mm",
    margins: { top: 15, right: 15, bottom: 15, left: 15 },
    ruler: {
      show_ruler: true,
      snap_to_grid: true,
      grid_mm: 5,
      guides: [],
    },
    blocks: [],
  };
}

export function parseReportDefinition(rawJson?: string): ReportDefinition {
  if (!rawJson || !rawJson.trim()) {
    return createDefaultDefinition();
  }
  try {
    const parsed = JSON.parse(rawJson) as Partial<ReportDefinition>;
    const base = createDefaultDefinition();
    const paperSize = parsed.paper_size ?? base.paper_size;
    const orientation = parsed.orientation ?? base.orientation ?? "portrait";
    const dims = resolvePaperDimensions(paperSize, orientation, parsed.width_mm, parsed.height_mm);
    return {
      paper_size: paperSize,
      orientation,
      width_mm: dims.widthMM,
      height_mm: dims.heightMM,
      unit: "mm",
      margins: {
        top: parsed.margins?.top ?? base.margins.top,
        right: parsed.margins?.right ?? base.margins.right,
        bottom: parsed.margins?.bottom ?? base.margins.bottom,
        left: parsed.margins?.left ?? base.margins.left,
      },
      ruler: {
        show_ruler: parsed.ruler?.show_ruler ?? true,
        snap_to_grid: parsed.ruler?.snap_to_grid ?? true,
        grid_mm: parsed.ruler?.grid_mm ?? 5,
        guides: Array.isArray(parsed.ruler?.guides) ? parsed.ruler.guides : [],
      },
      header: parsed.header,
      footer: parsed.footer,
      blocks: Array.isArray(parsed.blocks) ? parsed.blocks : [],
    };
  } catch {
    return createDefaultDefinition();
  }
}

export function serializeReportDefinition(def: ReportDefinition): string {
  const dims = resolvePaperDimensions(
    def.paper_size,
    def.orientation ?? "portrait",
    def.width_mm,
    def.height_mm,
  );
  const normalized: ReportDefinition = {
    ...def,
    unit: "mm",
    width_mm: dims.widthMM,
    height_mm: dims.heightMM,
  };
  return JSON.stringify(normalized, null, 2);
}
