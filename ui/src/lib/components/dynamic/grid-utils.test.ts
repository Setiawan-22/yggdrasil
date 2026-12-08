import { describe, expect, it } from "vitest";
import { create, type MessageInitShape } from "@bufbuild/protobuf";
import {
  GridColumnSchemaSchema,
  GridSchemaSchema,
  type GridColumnSchema,
} from "$gen/ygg/ui/v1/schema_pb";
import { FilterOperator, SortDirection } from "$gen/ygg/query/v1/query_pb";
import type { GridRowAction } from "$lib/contracts";
import {
  buildPermittedRowMenuItems,
  buildQueryRequest,
  clampPageSize,
  exportRowsToCsv,
  filterRowActions,
  formatGridCellValue,
  getSortedGridColumns,
  hasPermission,
  isBuiltinActionPermitted,
  neutralizeCsvCell,
  resolveGridCellPresentation,
  resolveInitialColumnVisibility,
  safeObserveElementRect,
  toggleSortClause,
} from "./grid-utils";

function makeCol(overrides: MessageInitShape<typeof GridColumnSchemaSchema>): GridColumnSchema {
  return create(GridColumnSchemaSchema, {
    name: "col",
    jsonName: "col",
    protoType: "string",
    label: "Col",
    order: 10,
    ...overrides,
  });
}

describe("grid-utils", () => {
  it("sorts grid columns by order and hides hidden columns initially", () => {
    const schema = create(GridSchemaSchema, {
      name: "helpdesk.v1.Ticket",
      columns: [
        makeCol({ name: "title", order: 20, hidden: false }),
        makeCol({ name: "id", order: 1, hidden: true }),
        makeCol({ name: "code", order: 10, hidden: false }),
      ],
    });

    const sorted = getSortedGridColumns(schema);
    expect(sorted.map((c) => c.name)).toEqual(["id", "code", "title"]);
    expect(resolveInitialColumnVisibility(sorted)).toEqual({
      id: false,
      code: true,
      title: true,
    });
  });

  it("builds QueryRequest across all operators, multi-sort, cursor pagination, and clamps bounds", () => {
    expect(clampPageSize(undefined)).toBe(25);
    expect(clampPageSize(-10)).toBe(25);
    expect(clampPageSize(0)).toBe(25);
    expect(clampPageSize(75)).toBe(75);
    expect(clampPageSize(999)).toBe(200);

    const req = buildQueryRequest({
      filters: [
        { field: "status", operator: FilterOperator.EQ, value: "OPEN" },
        { field: "priority", operator: FilterOperator.NEQ, value: "LOW" },
        { field: "title", operator: FilterOperator.CONTAINS, value: "printer" },
        { field: "code", operator: FilterOperator.STARTS_WITH, value: "TKT-" },
        { field: "estimated_hours", operator: FilterOperator.GT, value: "2" },
        { field: "estimated_cost", operator: FilterOperator.GTE, value: "100.00" },
        { field: "age_days", operator: FilterOperator.LT, value: "30" },
        { field: "score", operator: FilterOperator.LTE, value: "10" },
        { field: "branch_code", operator: FilterOperator.IN, value: "JKT, SBY, BDG" },
        { field: "deleted_at", operator: FilterOperator.IS_NULL },
        { field: "assigned_to", operator: FilterOperator.IS_NOT_NULL },
        { field: "invalid; DROP TABLE", operator: FilterOperator.EQ, value: "x" },
        { field: "ignored_empty", operator: FilterOperator.CONTAINS, value: "   " },
      ],
      sorts: [
        { field: "priority", direction: SortDirection.DESC },
        { field: "created_at", direction: SortDirection.ASC },
        { field: "priority", direction: SortDirection.ASC }, // duplicate field ignored
        { field: "code", direction: SortDirection.ASC },
        { field: "title", direction: SortDirection.ASC },
        { field: "status", direction: SortDirection.DESC },
        { field: "sixth_dropped", direction: SortDirection.ASC }, // capped at 5
      ],
      cursor: "cur_abc_123",
      pageSize: 500,
      search: "x".repeat(200),
    });

    expect(req.filters).toHaveLength(11);
    expect(req.filters.map((f) => f.operator)).toEqual([
      FilterOperator.EQ,
      FilterOperator.NEQ,
      FilterOperator.CONTAINS,
      FilterOperator.STARTS_WITH,
      FilterOperator.GT,
      FilterOperator.GTE,
      FilterOperator.LT,
      FilterOperator.LTE,
      FilterOperator.IN,
      FilterOperator.IS_NULL,
      FilterOperator.IS_NOT_NULL,
    ]);
    expect(req.filters[8].values).toEqual(["JKT", "SBY", "BDG"]);
    expect(req.sorts).toHaveLength(5);
    expect(req.sorts.map((s) => `${s.field}:${s.direction}`)).toEqual([
      `priority:${SortDirection.DESC}`,
      `created_at:${SortDirection.ASC}`,
      `code:${SortDirection.ASC}`,
      `title:${SortDirection.ASC}`,
      `status:${SortDirection.DESC}`,
    ]);
    expect(req.cursor).toBe("cur_abc_123");
    expect(req.pageSize).toBe(200);
    expect(req.search).toHaveLength(128);
  });

  it("cycles single and multi-sort clauses up to max 5", () => {
    let sorts = toggleSortClause([], "code", false);
    expect(sorts).toEqual([{ field: "code", direction: SortDirection.ASC }]);

    sorts = toggleSortClause(sorts, "code", false);
    expect(sorts).toEqual([{ field: "code", direction: SortDirection.DESC }]);

    sorts = toggleSortClause(sorts, "code", false);
    expect(sorts).toEqual([]);

    sorts = toggleSortClause([{ field: "code", direction: SortDirection.ASC }], "created_at", true);
    expect(sorts).toEqual([
      { field: "code", direction: SortDirection.ASC },
      { field: "created_at", direction: SortDirection.ASC },
    ]);
  });

  it("neutralizes CSV formula-injection prefixes (=, +, -, @, tab, CR)", () => {
    expect(neutralizeCsvCell("=CMD|'/C calc'!A0")).toBe("'=CMD|'/C calc'!A0");
    expect(neutralizeCsvCell("+1+1")).toBe("'+1+1");
    expect(neutralizeCsvCell("-42")).toBe("'-42");
    expect(neutralizeCsvCell("@SUM(A1:A2)")).toBe("'@SUM(A1:A2)");
    expect(neutralizeCsvCell("\t=1+1")).toBe("'\t=1+1");
    expect(neutralizeCsvCell("\r=1+1")).toBe("\"'\\r=1+1\"".replace("\\r", "\r"));
    expect(neutralizeCsvCell("  =HYPERLINK(\"http://evil\")")).toBe(
      "\"'  =HYPERLINK(\"\"http://evil\"\")\"",
    );

    const cols = [
      makeCol({ name: "code", jsonName: "code", label: "Code" }),
      makeCol({ name: "title", jsonName: "title", label: "Title" }),
    ];
    const csv = exportRowsToCsv(
      [
        { code: "TKT-001", title: "=2+2, urgent" },
        { code: "TKT-002", title: "Normal title" },
      ],
      cols,
    );
    expect(csv).toBe('Code,Title\nTKT-001,"\'=2+2, urgent"\nTKT-002,Normal title');
  });

  it("filters built-in and custom row actions strictly against grantedPermissions", () => {
    const customActions: GridRowAction<Record<string, unknown>>[] = [
      { id: "assign", label: "Assign", requiredAction: "ticket.assign", onSelect: () => {} },
      { id: "note", label: "Quick Note", onSelect: () => {} },
    ];

    expect(hasPermission(undefined, "ticket.assign")).toBe(false);
    expect(hasPermission([], "ticket.assign")).toBe(false);
    expect(hasPermission(["ticket.*"], "ticket.assign")).toBe(true);
    expect(filterRowActions(customActions, ["ticket.read"]).map((a) => a.id)).toEqual(["note"]);

    // Reader permissions allow read-based actions, never Edit/Delete or unassigned custom actions.
    expect(isBuiltinActionPermitted("helpdesk.v1.Ticket", "open", ["ticket.read"])).toBe(true);
    expect(isBuiltinActionPermitted("helpdesk.v1.Ticket", "edit", ["ticket.read"])).toBe(false);
    expect(isBuiltinActionPermitted("helpdesk.v1.Ticket", "delete", ["ticket.read"])).toBe(false);

    const readerMenu = buildPermittedRowMenuItems({
      schemaName: "helpdesk.v1.Ticket",
      grantedPermissions: ["ticket.read"],
      rowActions: customActions,
      hasOpenDetail: true,
      hasEdit: true,
      hasDelete: true,
      hasCopyableValue: true,
      onOpenDetail: () => {},
      onEdit: () => {},
      onCopy: () => {},
      onPrint: () => {},
      onExportRow: () => {},
      onDelete: () => {},
    });
    expect(readerMenu.map((m) => m.id)).toEqual([
      "builtin:open",
      "builtin:copy",
      "builtin:print",
      "builtin:export",
      "note",
    ]);

    const adminMenu = buildPermittedRowMenuItems({
      schemaName: "helpdesk.v1.Ticket",
      grantedPermissions: ["helpdesk.ticket.read", "helpdesk.ticket.update", "helpdesk.ticket.delete", "ticket.assign"],
      rowActions: customActions,
      hasOpenDetail: true,
      hasEdit: true,
      hasDelete: true,
      hasCopyableValue: true,
      onOpenDetail: () => {},
      onEdit: () => {},
      onCopy: () => {},
      onPrint: () => {},
      onExportRow: () => {},
      onDelete: () => {},
    });
    expect(adminMenu.map((m) => m.id)).toEqual([
      "builtin:open",
      "builtin:edit",
      "builtin:copy",
      "builtin:print",
      "builtin:export",
      "assign",
      "note",
      "builtin:delete",
    ]);
  });

  it("formats cell values cleanly for bool, decimal, money, timestamp, and empty values", () => {
    expect(formatGridCellValue(null, makeCol({ name: "x" }))).toBe("—");
    expect(formatGridCellValue(true, makeCol({ name: "active", protoType: "bool" }))).toBe("Yes");
    expect(
      formatGridCellValue("123456789012345678.50", makeCol({ name: "cost", widget: "decimal" })),
    ).toBe("123456789012345678.50");
    expect(
      formatGridCellValue("-0.00", makeCol({ name: "cost", widget: "decimal" })),
    ).toBe("0");
    expect(
      formatGridCellValue("150000", makeCol({ name: "cost", widget: "decimal" }), {
        currencyCode: "IDR",
        localeTag: "id-ID",
      }),
    ).toBe("Rp 150.000");

    const tsFormatted = formatGridCellValue(
      "2026-11-22T10:00:00Z",
      makeCol({ name: "created_at", protoType: "timestamp" }),
      { localeTag: "en-US" },
    );
    expect(tsFormatted).toContain("2026");
  });

  it("guards ResizeObserver cleanly in jsdom/SSR when ResizeObserver is undefined", () => {
    const originalRO = globalThis.ResizeObserver;
    // @ts-expect-error testing missing ResizeObserver environment
    delete globalThis.ResizeObserver;

    try {
      let observedRect: { width: number; height: number } | undefined;
      const cleanup = safeObserveElementRect(
        { scrollElement: null } as never,
        (rect) => {
          observedRect = rect;
        },
      );
      expect(observedRect).toEqual({ width: 800, height: 480 });
      expect(typeof cleanup).toBe("function");
      cleanup?.();
    } finally {
      globalThis.ResizeObserver = originalRO;
    }
  });

  it("resolves semantic badge, code, and text presentations for grid cells", () => {
    expect(
      resolveGridCellPresentation("pending_approval", makeCol({ name: "status" }), "pending_approval"),
    ).toEqual({ kind: "badge", text: "pending_approval", badgeVariant: "warning" });

    expect(
      resolveGridCellPresentation("resolved", makeCol({ name: "status" }), "resolved"),
    ).toEqual({ kind: "badge", text: "resolved", badgeVariant: "success" });

    expect(
      resolveGridCellPresentation(1, makeCol({ name: "priority", protoType: "int32" }), "1"),
    ).toEqual({ kind: "badge", text: "1 · Urgent", badgeVariant: "danger" });

    expect(
      resolveGridCellPresentation(true, makeCol({ name: "is_active", protoType: "bool" }), "Ya"),
    ).toEqual({ kind: "badge", text: "Ya", badgeVariant: "success" });

    expect(
      resolveGridCellPresentation("TKT-2026-0039", makeCol({ name: "ticket_no" }), "TKT-2026-0039"),
    ).toEqual({ kind: "code", text: "TKT-2026-0039" });

    expect(
      resolveGridCellPresentation("", makeCol({ name: "status" }), "—"),
    ).toEqual({ kind: "text", text: "—" });
  });
});
