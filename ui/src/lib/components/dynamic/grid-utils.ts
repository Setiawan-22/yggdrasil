import { create } from "@bufbuild/protobuf";
import type { Virtualizer } from "@tanstack/virtual-core";
import { observeElementRect, type Rect } from "@tanstack/virtual-core";
import type { GridColumnSchema, GridSchema } from "$gen/ygg/ui/v1/schema_pb";
import {
  FilterClauseSchema,
  FilterOperator,
  QueryRequestSchema,
  SortClauseSchema,
  SortDirection,
  type FilterClause,
  type QueryRequest,
  type SortClause,
} from "$gen/ygg/query/v1/query_pb";
import type { GridRowAction } from "$lib/contracts";
import type { BadgeVariant } from "$lib/components/ui/Badge.svelte";
import { formatMoney, parseDecimal } from "$lib/locale/decimal";
import { translate } from "$lib/locale/i18n";

export const DEFAULT_PAGE_SIZE = 25;
export const MAX_PAGE_SIZE = 200;
export const MAX_FILTERS = 25;
export const MAX_SORTS = 5;
export const MAX_IN_ITEMS = 100;
export const MAX_SEARCH_LEN = 128;
export const MAX_CURSOR_LEN = 512;

const QUERY_FIELD_RE = /^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)*$/;
const FORMULA_PREFIX_RE = /^[=+\-@\t\r]/;
const LEADING_WS_FORMULA_RE = /^[\t\r ]+[=+\-@]/;

export type BuiltinGridActionKind = "open" | "edit" | "copy" | "print" | "export" | "delete";

export interface GridFilterInput {
  field: string;
  operator: FilterOperator;
  value?: string;
  values?: string[];
}

export interface GridSortInput {
  field: string;
  direction: SortDirection;
}

export interface BuildQueryRequestInput {
  filters?: readonly GridFilterInput[];
  sorts?: readonly GridSortInput[];
  cursor?: string;
  pageSize?: number;
  search?: string;
}

export interface FilterOperatorOption {
  operator: FilterOperator;
  label: string;
  needsValue: boolean;
  multiValue: boolean;
}

export const FILTER_OPERATOR_OPTIONS: readonly FilterOperatorOption[] = [
  { operator: FilterOperator.EQ, label: "=", needsValue: true, multiValue: false },
  { operator: FilterOperator.NEQ, label: "!=", needsValue: true, multiValue: false },
  { operator: FilterOperator.CONTAINS, label: "Contains", needsValue: true, multiValue: false },
  { operator: FilterOperator.STARTS_WITH, label: "Starts with", needsValue: true, multiValue: false },
  { operator: FilterOperator.GT, label: ">", needsValue: true, multiValue: false },
  { operator: FilterOperator.GTE, label: ">=", needsValue: true, multiValue: false },
  { operator: FilterOperator.LT, label: "<", needsValue: true, multiValue: false },
  { operator: FilterOperator.LTE, label: "<=", needsValue: true, multiValue: false },
  { operator: FilterOperator.IN, label: "In list", needsValue: true, multiValue: true },
  { operator: FilterOperator.IS_NULL, label: "Is empty", needsValue: false, multiValue: false },
  { operator: FilterOperator.IS_NOT_NULL, label: "Is not empty", needsValue: false, multiValue: false },
];

export interface ResolvedRowMenuItem<T extends Record<string, unknown>> {
  id: string;
  label: string;
  danger?: boolean;
  separatorBefore?: boolean;
  kind: BuiltinGridActionKind | "custom";
  onSelect: (row: T) => void | Promise<void>;
}

function humanizeColumnName(raw: string): string {
  return raw
    .replace(/[_-]+/g, " ")
    .trim()
    .replace(/\b\w/g, (ch) => ch.toUpperCase());
}

export function getSortedGridColumns(schema: GridSchema): GridColumnSchema[] {
  return schema.columns
    .map((col, idx) => ({ col, idx }))
    .sort((a, b) => a.col.order - b.col.order || a.idx - b.idx)
    .map((entry) => entry.col);
}

export function getColumnLabel(col: Pick<GridColumnSchema, "name" | "label" | "i18nKey">): string {
  const fallback = col.label || humanizeColumnName(col.name);
  if (col.i18nKey) {
    return translate(col.i18nKey, undefined, fallback);
  }
  return fallback;
}

export function resolveInitialColumnVisibility(
  columns: readonly GridColumnSchema[],
): Record<string, boolean> {
  const visibility: Record<string, boolean> = {};
  for (const col of columns) {
    visibility[col.name] = !col.hidden;
  }
  return visibility;
}

export function resolveRowValue(
  row: Record<string, unknown>,
  col: Pick<GridColumnSchema, "name" | "jsonName">,
): unknown {
  if (col.name in row && row[col.name] !== undefined) {
    return row[col.name];
  }
  if (col.jsonName && col.jsonName in row) {
    return row[col.jsonName];
  }
  return undefined;
}

export function clampPageSize(pageSize?: number): number {
  if (pageSize === undefined || !Number.isFinite(pageSize) || pageSize <= 0) {
    return DEFAULT_PAGE_SIZE;
  }
  return Math.min(MAX_PAGE_SIZE, Math.trunc(pageSize));
}

export function isValidQueryField(field: string): boolean {
  return field.length >= 1 && field.length <= 64 && QUERY_FIELD_RE.test(field);
}

export function buildQueryRequest(input: BuildQueryRequestInput = {}): QueryRequest {
  const filters: FilterClause[] = [];

  for (const rawFilter of input.filters ?? []) {
    if (filters.length >= MAX_FILTERS) {
      break;
    }
    const field = rawFilter.field.trim();
    if (!isValidQueryField(field) || rawFilter.operator === FilterOperator.UNSPECIFIED) {
      continue;
    }

    if (
      rawFilter.operator === FilterOperator.IS_NULL ||
      rawFilter.operator === FilterOperator.IS_NOT_NULL
    ) {
      filters.push(
        create(FilterClauseSchema, {
          field,
          operator: rawFilter.operator,
          value: "",
          values: [],
        }),
      );
      continue;
    }

    if (rawFilter.operator === FilterOperator.IN) {
      const list = (
        rawFilter.values && rawFilter.values.length > 0
          ? rawFilter.values
          : (rawFilter.value ?? "").split(",")
      )
        .map((item) => item.trim())
        .filter((item) => item.length > 0)
        .slice(0, MAX_IN_ITEMS);

      if (list.length === 0) {
        continue;
      }

      filters.push(
        create(FilterClauseSchema, {
          field,
          operator: FilterOperator.IN,
          value: "",
          values: list,
        }),
      );
      continue;
    }

    const val = (rawFilter.value ?? "").trim();
    if (val === "") {
      continue;
    }

    filters.push(
      create(FilterClauseSchema, {
        field,
        operator: rawFilter.operator,
        value: val,
        values: [],
      }),
    );
  }

  const sorts: SortClause[] = [];
  const seenSortFields = new Set<string>();
  for (const rawSort of input.sorts ?? []) {
    if (sorts.length >= MAX_SORTS) {
      break;
    }
    const field = rawSort.field.trim();
    if (
      !isValidQueryField(field) ||
      rawSort.direction === SortDirection.UNSPECIFIED ||
      seenSortFields.has(field)
    ) {
      continue;
    }
    seenSortFields.add(field);
    sorts.push(
      create(SortClauseSchema, {
        field,
        direction: rawSort.direction,
      }),
    );
  }

  const search = (input.search ?? "").trim().slice(0, MAX_SEARCH_LEN);
  const cursor = (input.cursor ?? "").trim().slice(0, MAX_CURSOR_LEN);
  const pageSize = clampPageSize(input.pageSize);

  return create(QueryRequestSchema, {
    filters,
    sorts,
    cursor,
    pageSize,
    search,
  });
}

export function toggleSortClause(
  current: readonly GridSortInput[],
  field: string,
  multi: boolean,
): GridSortInput[] {
  const existingIdx = current.findIndex((s) => s.field === field);
  const existing = existingIdx >= 0 ? current[existingIdx] : undefined;

  let nextDirection: SortDirection | null = SortDirection.ASC;
  if (existing?.direction === SortDirection.ASC) {
    nextDirection = SortDirection.DESC;
  } else if (existing?.direction === SortDirection.DESC) {
    nextDirection = null;
  }

  if (!multi) {
    return nextDirection ? [{ field, direction: nextDirection }] : [];
  }

  const next = current.slice();
  if (existingIdx >= 0) {
    if (nextDirection === null) {
      next.splice(existingIdx, 1);
    } else {
      next[existingIdx] = { field, direction: nextDirection };
    }
    return next;
  }

  if (nextDirection === null) {
    return next;
  }
  if (next.length >= MAX_SORTS) {
    next.shift();
  }
  next.push({ field, direction: nextDirection });
  return next;
}

export function neutralizeCsvCell(raw: unknown): string {
  let str: string;
  if (raw === null || raw === undefined) {
    str = "";
  } else if (Array.isArray(raw)) {
    str = raw.map((item) => (item == null ? "" : String(item))).join("; ");
  } else if (raw instanceof Date) {
    str = Number.isNaN(raw.getTime()) ? "" : raw.toISOString();
  } else if (typeof raw === "object") {
    str = JSON.stringify(raw);
  } else {
    str = String(raw);
  }

  // Neutralize spreadsheet formula triggers (=, +, -, @, tab, CR) per OWASP CSV Injection guidance.
  const safe =
    str.length > 0 && (FORMULA_PREFIX_RE.test(str) || LEADING_WS_FORMULA_RE.test(str))
      ? `'${str}`
      : str;

  if (/[",\n\r]/.test(safe)) {
    return `"${safe.replace(/"/g, '""')}"`;
  }
  return safe;
}

export function exportRowsToCsv<T extends Record<string, unknown>>(
  rows: readonly T[],
  columns: readonly GridColumnSchema[],
  options: { headerMode?: "label" | "name" } = {},
): string {
  const headerMode = options.headerMode ?? "label";
  const headerLine = columns
    .map((col) => neutralizeCsvCell(headerMode === "name" ? col.name : getColumnLabel(col)))
    .join(",");

  const bodyLines = rows.map((row) =>
    columns.map((col) => neutralizeCsvCell(resolveRowValue(row, col))).join(","),
  );

  return [headerLine, ...bodyLines].join("\n");
}

function normalizeSchemaSegments(schemaName: string): {
  stem: string;
  modulePrefix: string;
  qualified: string;
  full: string;
} {
  const cleaned = schemaName.trim();
  if (!cleaned) {
    return { stem: "", modulePrefix: "", qualified: "", full: "" };
  }
  const parts = cleaned.split(".").filter(Boolean);
  const rawLast = parts[parts.length - 1] ?? "";
  const stem = rawLast
    .replace(/([a-z0-9])([A-Z])/g, "$1_$2")
    .toLowerCase();
  const modulePrefix = parts.length > 1 ? parts[0].toLowerCase() : "";
  const qualified = modulePrefix && stem ? `${modulePrefix}.${stem}` : stem;
  const full = parts.map((p) => p.replace(/([a-z0-9])([A-Z])/g, "$1_$2").toLowerCase()).join(".");
  return { stem, modulePrefix, qualified, full };
}

export function hasPermission(
  grantedPermissions: readonly string[] | undefined,
  requiredAction?: string,
): boolean {
  if (!requiredAction) {
    return true;
  }
  if (!grantedPermissions || grantedPermissions.length === 0) {
    return false;
  }
  const target = requiredAction.trim();
  for (const granted of grantedPermissions) {
    if (granted === "*" || granted === target) {
      return true;
    }
    if (granted.endsWith(".*")) {
      const prefix = granted.slice(0, -1);
      if (target.startsWith(prefix)) {
        return true;
      }
    }
  }
  return false;
}

const BUILTIN_VERB_SYNONYMS: Record<BuiltinGridActionKind, readonly string[]> = {
  open: ["read", "view", "open", "detail", "list"],
  edit: ["update", "edit", "write"],
  copy: ["copy", "read", "view", "list"],
  print: ["print", "read", "view"],
  export: ["export", "read"],
  delete: ["delete", "remove"],
};

export function isBuiltinActionPermitted(
  schemaName: string,
  actionKind: BuiltinGridActionKind,
  grantedPermissions: readonly string[] | undefined,
): boolean {
  if (!grantedPermissions || grantedPermissions.length === 0) {
    return false;
  }
  if (grantedPermissions.includes("*")) {
    return true;
  }

  const { stem, qualified, full } = normalizeSchemaSegments(schemaName);
  const verbs = BUILTIN_VERB_SYNONYMS[actionKind];
  const prefixes = Array.from(new Set([full, qualified, stem].filter(Boolean)));

  for (const verb of verbs) {
    if (hasPermission(grantedPermissions, verb)) {
      return true;
    }
    for (const prefix of prefixes) {
      if (
        hasPermission(grantedPermissions, `${prefix}.${verb}`) ||
        hasPermission(grantedPermissions, `${prefix}:${verb}`)
      ) {
        return true;
      }
    }
  }
  return false;
}

export function filterRowActions<T extends Record<string, unknown>>(
  actions: readonly GridRowAction<T>[],
  grantedPermissions: readonly string[] | undefined,
): GridRowAction<T>[] {
  return actions.filter((action) => hasPermission(grantedPermissions, action.requiredAction));
}

export interface BuildRowMenuOptions<T extends Record<string, unknown>> {
  schemaName: string;
  grantedPermissions?: readonly string[];
  rowActions?: readonly GridRowAction<T>[];
  hasOpenDetail?: boolean;
  hasEdit?: boolean;
  hasDelete?: boolean;
  hasCopyableValue?: boolean;
  onOpenDetail?: (row: T) => void;
  onEdit?: (row: T) => void;
  onCopy?: (row: T) => void | Promise<void>;
  onPrint?: (row: T) => void;
  onExportRow?: (row: T) => void;
  onDelete?: (row: T) => void;
}

export function buildPermittedRowMenuItems<T extends Record<string, unknown>>(
  opts: BuildRowMenuOptions<T>,
): ResolvedRowMenuItem<T>[] {
  const items: ResolvedRowMenuItem<T>[] = [];
  const perms = opts.grantedPermissions;

  if (
    opts.hasOpenDetail &&
    opts.onOpenDetail &&
    isBuiltinActionPermitted(opts.schemaName, "open", perms)
  ) {
    items.push({
      id: "builtin:open",
      kind: "open",
      label: translate("ui.action.open_detail", undefined, "Open Detail"),
      onSelect: opts.onOpenDetail,
    });
  }

  if (opts.hasEdit && opts.onEdit && isBuiltinActionPermitted(opts.schemaName, "edit", perms)) {
    items.push({
      id: "builtin:edit",
      kind: "edit",
      label: translate("ui.action.edit", undefined, "Edit"),
      onSelect: opts.onEdit,
    });
  }

  if (
    opts.hasCopyableValue &&
    opts.onCopy &&
    isBuiltinActionPermitted(opts.schemaName, "copy", perms)
  ) {
    items.push({
      id: "builtin:copy",
      kind: "copy",
      label: translate("ui.action.copy_id", undefined, "Copy ID/Code"),
      onSelect: opts.onCopy,
    });
  }

  if (opts.onPrint && isBuiltinActionPermitted(opts.schemaName, "print", perms)) {
    items.push({
      id: "builtin:print",
      kind: "print",
      label: translate("ui.action.print", undefined, "Print"),
      onSelect: opts.onPrint,
    });
  }

  if (opts.onExportRow && isBuiltinActionPermitted(opts.schemaName, "export", perms)) {
    items.push({
      id: "builtin:export",
      kind: "export",
      label: translate("ui.action.export_row", undefined, "Export Row"),
      onSelect: opts.onExportRow,
    });
  }

  for (const custom of filterRowActions(opts.rowActions ?? [], perms)) {
    items.push({
      id: custom.id,
      kind: "custom",
      label: custom.label,
      danger: custom.danger,
      separatorBefore: custom.separatorBefore,
      onSelect: custom.onSelect,
    });
  }

  if (
    opts.hasDelete &&
    opts.onDelete &&
    isBuiltinActionPermitted(opts.schemaName, "delete", perms)
  ) {
    items.push({
      id: "builtin:delete",
      kind: "delete",
      label: translate("ui.action.delete", undefined, "Delete"),
      danger: true,
      separatorBefore: items.length > 0,
      onSelect: opts.onDelete,
    });
  }

  return items;
}

export function isNumericColumn(
  col: Pick<GridColumnSchema, "protoType" | "widget">,
): boolean {
  if (col.widget === "decimal" || col.protoType === "decimal") {
    return true;
  }
  switch (col.protoType) {
    case "int32":
    case "sint32":
    case "sfixed32":
    case "uint32":
    case "fixed32":
    case "int64":
    case "sint64":
    case "sfixed64":
    case "uint64":
    case "fixed64":
    case "double":
    case "float":
    case "timestamp":
      return true;
    default:
      return col.widget === "number" || col.widget === "datetime";
  }
}

export function formatGridCellValue(
  value: unknown,
  col: Pick<GridColumnSchema, "name" | "protoType" | "widget">,
  options: { currencyCode?: string; localeTag?: string; emptyText?: string } = {},
): string {
  const emptyText = options.emptyText ?? "—";
  if (value === null || value === undefined || value === "") {
    return emptyText;
  }

  if (col.protoType === "bool") {
    const boolVal =
      typeof value === "string" ? value.trim().toLowerCase() === "true" : Boolean(value);
    return boolVal
      ? translate("ui.common.yes", undefined, "Yes")
      : translate("ui.common.no", undefined, "No");
  }

  if (col.widget === "decimal" || col.protoType === "decimal") {
    const rawStr = String(value).trim();
    if (!rawStr) {
      return emptyText;
    }
    try {
      const dec = parseDecimal(rawStr);
      if (options.currencyCode) {
        return formatMoney(dec, options.currencyCode, options.localeTag);
      }
      return dec.isZero() ? "0" : rawStr.replace(/^\+/, "");
    } catch {
      return rawStr;
    }
  }

  if (col.protoType === "timestamp" || col.widget === "datetime") {
    const parsed = value instanceof Date ? value : new Date(String(value));
    if (Number.isNaN(parsed.getTime())) {
      return String(value);
    }
    try {
      return new Intl.DateTimeFormat(options.localeTag || "en-US", {
        dateStyle: "medium",
        timeStyle: "short",
      }).format(parsed);
    } catch {
      return parsed.toISOString();
    }
  }

  if (Array.isArray(value)) {
    return value.length === 0 ? emptyText : value.map((item) => String(item ?? "")).join(", ");
  }

  if (typeof value === "object") {
    return JSON.stringify(value);
  }

  return String(value);
}

export interface GridCellPresentation {
  kind: "badge" | "code" | "text";
  text: string;
  badgeVariant?: BadgeVariant;
}

/**
 * Derives semantic cell highlighting (status/priority/bool pills, monospace codes)
 * from column schema metadata and cell values, matching Yggdrasil design tokens.
 */
export function resolveGridCellPresentation(
  value: unknown,
  col: Pick<GridColumnSchema, "name" | "protoType" | "widget">,
  formattedText: string,
): GridCellPresentation {
  if (value === null || value === undefined || value === "" || formattedText === "—") {
    return { kind: "text", text: formattedText };
  }

  const colName = col.name.toLowerCase();
  const widget = (col.widget ?? "").toLowerCase();
  const normVal = String(value).trim().toLowerCase();

  if (colName === "priority" || widget === "priority") {
    switch (normVal) {
      case "1":
      case "urgent":
        return { kind: "badge", text: formattedText === "1" ? "1 · Urgent" : formattedText, badgeVariant: "danger" };
      case "2":
      case "high":
        return { kind: "badge", text: formattedText === "2" ? "2 · High" : formattedText, badgeVariant: "warning" };
      case "3":
      case "medium":
        return { kind: "badge", text: formattedText === "3" ? "3 · Medium" : formattedText, badgeVariant: "primary" };
      case "4":
      case "low":
        return { kind: "badge", text: formattedText === "4" ? "4 · Low" : formattedText, badgeVariant: "muted" };
      default:
        return { kind: "badge", text: formattedText, badgeVariant: "default" };
    }
  }

  if (colName === "status" || colName.endsWith("_status") || widget === "badge" || widget === "status") {
    const clean = normVal.replace(/[\s-]+/g, "_");
    switch (clean) {
      case "open":
      case "active":
      case "published":
        return { kind: "badge", text: formattedText, badgeVariant: "primary" };
      case "pending_approval":
      case "pending":
      case "in_progress":
      case "running":
      case "retryable":
      case "invited":
        return { kind: "badge", text: formattedText, badgeVariant: "warning" };
      case "resolved":
      case "approved":
      case "completed":
      case "sent":
      case "success":
      case "read":
        return { kind: "badge", text: formattedText, badgeVariant: "success" };
      case "rejected":
      case "failed":
      case "discarded":
      case "error":
      case "suspended":
        return { kind: "badge", text: formattedText, badgeVariant: "danger" };
      case "closed":
      case "cancelled":
      case "disabled":
      case "inactive":
        return { kind: "badge", text: formattedText, badgeVariant: "muted" };
      default:
        return { kind: "badge", text: formattedText, badgeVariant: "default" };
    }
  }

  if (col.protoType === "bool") {
    const boolVal = typeof value === "string" ? normVal === "true" : Boolean(value);
    return {
      kind: "badge",
      text: formattedText,
      badgeVariant: boolVal ? "success" : "muted",
    };
  }

  if (
    colName === "code" ||
    colName.endsWith("_no") ||
    colName.endsWith("_code") ||
    widget === "code"
  ) {
    return { kind: "code", text: formattedText };
  }

  return { kind: "text", text: formattedText };
}

/**
 * Wraps @tanstack/virtual-core's observeElementRect so SSR and jsdom environments
 * lacking ResizeObserver still report deterministic fallback dimensions.
 */
export function safeObserveElementRect<T extends Element>(
  instance: Virtualizer<T, any>,
  cb: (rect: Rect) => void,
): (() => void) | undefined {
  if (typeof window === "undefined" || typeof ResizeObserver === "undefined") {
    const el = instance.scrollElement;
    cb({
      width: el && el.clientWidth > 0 ? el.clientWidth : 800,
      height: el && el.clientHeight > 0 ? el.clientHeight : 480,
    });
    return () => {};
  }
  return observeElementRect(instance, cb);
}
