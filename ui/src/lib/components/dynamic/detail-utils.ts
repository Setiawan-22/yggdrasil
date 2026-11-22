import type { Component } from "svelte";
import type { FieldSchema, FormSchema } from "$gen/ygg/ui/v1/schema_pb";
import type { EntityTab } from "$lib/contracts";
import { loadBuiltinComponent } from "$lib/component-registry";
import { formatMoney, parseDecimal } from "$lib/locale/decimal";
import { translate } from "$lib/locale/i18n";
import { getEnumOptionLabel, isDecimalField } from "./form-utils";
import { hasPermission } from "./grid-utils";

export type BuiltinComponentLoader = (key: string) => Promise<Component<any> | null>;

export type BuiltinResolution =
  | {
      mode: "builtin";
      component: Component<any>;
      fallbackSchema?: FormSchema;
      reason?: undefined;
      message?: undefined;
    }
  | {
      mode: "schema_fallback";
      component: null;
      fallbackSchema: FormSchema;
      reason: "missing_key" | "not_registered" | "load_error";
      message: string;
    };

export type DetailStatusVariant = "default" | "primary" | "success" | "warning" | "danger";

export const STATUS_BADGE_CLASSES: Record<DetailStatusVariant, string> = {
  default: "border-ygg-border bg-ygg-surface-muted text-ygg-text-muted",
  primary: "border-ygg-primary bg-ygg-primary-subtle text-ygg-primary",
  success: "border-ygg-success bg-ygg-success-bg text-ygg-success",
  warning: "border-ygg-warning bg-ygg-warning-bg text-ygg-warning",
  danger: "border-ygg-danger bg-ygg-danger-bg text-ygg-danger",
};

export async function resolveBuiltinOrFallback(
  componentKey: string | undefined,
  fallbackSchema: FormSchema,
  loader: BuiltinComponentLoader = loadBuiltinComponent,
): Promise<BuiltinResolution> {
  const key = (componentKey ?? "").trim();
  if (!key) {
    return {
      mode: "schema_fallback",
      component: null,
      fallbackSchema,
      reason: "missing_key",
      message: translate(
        "ui.detail.fallback_missing_key",
        undefined,
        "No custom component key configured. Showing schema summary.",
      ),
    };
  }

  try {
    const loaded = await loader(key);
    if (loaded) {
      return {
        mode: "builtin",
        component: loaded,
      };
    }
    return {
      mode: "schema_fallback",
      component: null,
      fallbackSchema,
      reason: "not_registered",
      message: translate(
        "ui.view.builtin_fallback",
        { key },
        `Built-in component "${key}" is not registered in this client bundle. Showing schema fallback.`,
      ),
    };
  } catch {
    return {
      mode: "schema_fallback",
      component: null,
      fallbackSchema,
      reason: "load_error",
      message: translate(
        "ui.detail.fallback_load_error",
        { key },
        `Component "${key}" failed to load. Showing schema summary.`,
      ),
    };
  }
}

export function filterPermittedTabs(
  tabs: readonly EntityTab[] | undefined,
  grantedPermissions: readonly string[] | undefined,
): EntityTab[] {
  if (!tabs || tabs.length === 0) {
    return [];
  }
  return tabs.filter((tab) => hasPermission(grantedPermissions, tab.requiredAction));
}

export function isDetailNumericField(field: FieldSchema): boolean {
  if (isDecimalField(field)) {
    return true;
  }
  switch (field.protoType) {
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
      return field.widget === "number" || field.widget === "datetime";
  }
}

export function formatDetailFieldValue(
  field: FieldSchema,
  record: Record<string, unknown>,
  options: { currencyCode?: string; localeTag?: string; emptyText?: string } = {},
): string {
  const emptyText = options.emptyText ?? "—";
  const raw = record[field.name] ?? (field.jsonName ? record[field.jsonName] : undefined);

  if (raw === null || raw === undefined || raw === "") {
    return emptyText;
  }

  if (field.repeated) {
    const items = Array.isArray(raw) ? raw : [raw];
    if (items.length === 0) {
      return emptyText;
    }
    return items.map((item) => formatSingleDetailValue(field, item, options)).join(", ");
  }

  return formatSingleDetailValue(field, raw, options);
}

function formatSingleDetailValue(
  field: FieldSchema,
  raw: unknown,
  options: { currencyCode?: string; localeTag?: string; emptyText?: string },
): string {
  const emptyText = options.emptyText ?? "—";
  if (raw === null || raw === undefined || raw === "") {
    return emptyText;
  }

  if (field.protoType === "bool") {
    const boolVal = typeof raw === "string" ? raw.trim().toLowerCase() === "true" : Boolean(raw);
    return boolVal
      ? translate("ui.common.yes", undefined, "Yes")
      : translate("ui.common.no", undefined, "No");
  }

  if (field.protoType === "enum" && field.enumOptions.length > 0) {
    const rawStr = String(raw);
    const match = field.enumOptions.find(
      (opt) => opt.value === rawStr || String(opt.number) === rawStr,
    );
    if (match) {
      return getEnumOptionLabel(match);
    }
  }

  if (isDecimalField(field)) {
    const rawStr = String(raw).trim();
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

  if (field.protoType === "timestamp" || field.widget === "datetime") {
    const parsed = raw instanceof Date ? raw : new Date(String(raw));
    if (Number.isNaN(parsed.getTime())) {
      return String(raw);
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

  if (typeof raw === "object") {
    return JSON.stringify(raw);
  }

  return String(raw);
}
