import type { Component } from "svelte";
import type { JsonObject, JsonValue } from "@bufbuild/protobuf";
import type { EnumOption, FieldSchema, FormSchema } from "$gen/ygg/ui/v1/schema_pb";
import type { FieldErrorInfo, FormWidgetProps } from "$lib/contracts";
import { guardDecimalInput } from "$lib/locale/decimal";
import { translate } from "$lib/locale/i18n";

export interface FormSection {
  group: string;
  label: string;
  fields: FieldSchema[];
}

export type SectionRenderItem =
  | { kind: "field"; field: FieldSchema }
  | { kind: "oneof"; oneofName: string; label: string; fields: FieldSchema[] };

export interface InitializedFormState {
  values: Record<string, unknown>;
  activeOneofs: Record<string, string>;
}

export type GuardDecimalResult =
  | { ok: true; values: Record<string, string | string[]> }
  | { ok: false; errors: Record<string, FieldErrorInfo[]> };

const INT32_MIN = -2147483648;
const INT32_MAX = 2147483647;
const UINT32_MAX = 4294967295;
const INT64_MIN = -9223372036854775808n;
const INT64_MAX = 9223372036854775807n;
const UINT64_MAX = 18446744073709551615n;

const SIGNED_INT_RE = /^[+-]?\d+$/;
const UNSIGNED_INT_RE = /^\+?\d+$/;
const DATETIME_LOCAL_RE = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}(:\d{2})?$/;

export function humanizeIdentifier(raw: string): string {
  return raw
    .replace(/[_-]+/g, " ")
    .trim()
    .replace(/\b\w/g, (ch) => ch.toUpperCase());
}

export function getFieldLabel(field: FieldSchema): string {
  const fallback = field.label || humanizeIdentifier(field.name);
  if (field.i18nKey) {
    return translate(field.i18nKey, undefined, fallback);
  }
  return fallback;
}

export function getEnumOptionLabel(option: EnumOption): string {
  const fallback = option.label || humanizeIdentifier(option.value);
  if (option.i18nKey) {
    return translate(option.i18nKey, undefined, fallback);
  }
  return fallback;
}

export function formatFieldErrorMessage(err: FieldErrorInfo): string {
  if (err.message) {
    return err.message;
  }
  if (err.i18nKey) {
    return translate(err.i18nKey, err.params, err.code || err.i18nKey);
  }
  return err.code || translate("err.validation.failed", undefined, "Invalid value");
}

export function isDecimalField(field: FieldSchema): boolean {
  return field.widget === "decimal" || field.protoType === "decimal";
}

export function resolveWidgetKind(field: FieldSchema): string {
  if (field.widget) {
    return field.widget;
  }
  switch (field.protoType) {
    case "enum":
      return "select";
    case "bool":
      return "switch";
    case "timestamp":
      return "datetime";
    case "decimal":
      return "decimal";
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
      return "number";
    default:
      return "text";
  }
}

export function resolveWidgetComponent(
  field: FieldSchema,
  widgetRegistry?: Record<string, Component<FormWidgetProps>>,
): Component<FormWidgetProps> | undefined {
  if (!widgetRegistry) {
    return undefined;
  }
  if (field.widget && widgetRegistry[field.widget]) {
    return widgetRegistry[field.widget];
  }
  if (field.name && widgetRegistry[field.name]) {
    return widgetRegistry[field.name];
  }
  return undefined;
}

export function groupFormFields(schema: FormSchema): FormSection[] {
  const visible = schema.fields
    .filter((f) => !f.hidden)
    .slice()
    .sort((a, b) => a.order - b.order || a.number - b.number);

  const grouped = new Map<string, FieldSchema[]>();
  for (const field of visible) {
    const group = field.group || "general";
    const bucket = grouped.get(group);
    if (bucket) {
      bucket.push(field);
    } else {
      grouped.set(group, [field]);
    }
  }

  return Array.from(grouped.entries()).map(([group, fields]) => ({
    group,
    label: translate(`ui.form.group.${group}`, undefined, humanizeIdentifier(group)),
    fields,
  }));
}

export function buildSectionRenderItems(fields: readonly FieldSchema[]): SectionRenderItem[] {
  const items: SectionRenderItem[] = [];
  const oneofMap = new Map<string, { kind: "oneof"; oneofName: string; label: string; fields: FieldSchema[] }>();

  for (const field of fields) {
    if (!field.oneof) {
      items.push({ kind: "field", field });
      continue;
    }

    const existing = oneofMap.get(field.oneof);
    if (existing) {
      existing.fields.push(field);
    } else {
      const groupItem: { kind: "oneof"; oneofName: string; label: string; fields: FieldSchema[] } = {
        kind: "oneof",
        oneofName: field.oneof,
        label: translate(
          `ui.form.oneof.${field.oneof}`,
          undefined,
          humanizeIdentifier(field.oneof),
        ),
        fields: [field],
      };
      oneofMap.set(field.oneof, groupItem);
      items.push(groupItem);
    }
  }

  return items;
}

export function toDatetimeLocalInput(raw: unknown): string {
  if (raw === undefined || raw === null || raw === "") {
    return "";
  }
  if (typeof raw === "string") {
    const trimmed = raw.trim();
    if (!trimmed) {
      return "";
    }
    if (DATETIME_LOCAL_RE.test(trimmed)) {
      return trimmed.slice(0, 16);
    }
    const parsed = new Date(trimmed);
    if (Number.isNaN(parsed.getTime())) {
      return trimmed;
    }
    return formatDateAsLocalInput(parsed);
  }
  if (raw instanceof Date && !Number.isNaN(raw.getTime())) {
    return formatDateAsLocalInput(raw);
  }
  return "";
}

function formatDateAsLocalInput(date: Date): string {
  const pad = (n: number) => String(n).padStart(2, "0");
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}T${pad(date.getHours())}:${pad(date.getMinutes())}`;
}

function normalizeInitialSingleValue(field: FieldSchema, raw: unknown): string | boolean {
  if (field.protoType === "bool") {
    if (typeof raw === "string") {
      return raw.trim().toLowerCase() === "true";
    }
    return Boolean(raw);
  }
  if (field.protoType === "timestamp" || field.widget === "datetime") {
    return toDatetimeLocalInput(raw);
  }
  if (raw === undefined || raw === null) {
    return "";
  }
  return String(raw);
}

export function initFormState(
  schema: FormSchema,
  initialValues?: Record<string, unknown>,
): InitializedFormState {
  const values: Record<string, unknown> = {};
  const activeOneofs: Record<string, string> = {};

  for (const field of schema.fields) {
    if (field.hidden) {
      continue;
    }

    const raw = initialValues?.[field.name] ?? initialValues?.[field.jsonName];

    if (field.repeated) {
      if (Array.isArray(raw)) {
        values[field.name] = raw.map((item) => normalizeInitialSingleValue(field, item));
      } else {
        values[field.name] = [];
      }
    } else {
      values[field.name] = normalizeInitialSingleValue(field, raw);
    }

    if (field.oneof) {
      const hasInitial =
        raw !== undefined &&
        raw !== null &&
        (Array.isArray(raw) ? raw.length > 0 : String(raw).trim() !== "");
      if (hasInitial && !activeOneofs[field.oneof]) {
        activeOneofs[field.oneof] = field.name;
      }
    }
  }

  // Ensure every non-hidden oneof group defaults to its first visible field when no initial value was set.
  const ordered = schema.fields
    .filter((f) => !f.hidden && Boolean(f.oneof))
    .slice()
    .sort((a, b) => a.order - b.order || a.number - b.number);
  for (const field of ordered) {
    if (!activeOneofs[field.oneof]) {
      activeOneofs[field.oneof] = field.name;
    }
  }

  return { values, activeOneofs };
}

export function isFieldActiveInOneof(
  field: FieldSchema,
  activeOneofs?: Record<string, string>,
): boolean {
  if (!field.oneof) {
    return true;
  }
  if (!activeOneofs || !activeOneofs[field.oneof]) {
    return true;
  }
  return activeOneofs[field.oneof] === field.name;
}

function makeClientError(
  field: FieldSchema,
  code: string,
  i18nKey: string,
  fallbackMessage: string,
  params: Record<string, string> = {},
): FieldErrorInfo {
  const label = getFieldLabel(field);
  const fullParams = { field: label, ...params };
  return {
    field: field.name,
    code,
    i18nKey,
    params: fullParams,
    message: translate(i18nKey, fullParams, fallbackMessage),
  };
}

function validateScalarValue(field: FieldSchema, raw: unknown): FieldErrorInfo | null {
  if (isDecimalField(field)) {
    const res = guardDecimalInput(raw, field.name, false);
    return res.ok ? null : res.error;
  }

  if (field.protoType === "bool") {
    return null;
  }

  const str = typeof raw === "string" ? raw.trim() : raw == null ? "" : String(raw).trim();
  if (str === "") {
    return null;
  }

  switch (field.protoType) {
    case "int32":
    case "sint32":
    case "sfixed32": {
      if (!SIGNED_INT_RE.test(str)) {
        return makeClientError(
          field,
          "INVALID_INTEGER",
          "err.validation.invalid_integer",
          `${getFieldLabel(field)} must be a valid integer.`,
        );
      }
      const n = Number(str);
      if (!Number.isSafeInteger(n) || n < INT32_MIN || n > INT32_MAX) {
        return makeClientError(
          field,
          "OUT_OF_RANGE",
          "err.validation.out_of_range",
          `${getFieldLabel(field)} is out of 32-bit integer range.`,
        );
      }
      return null;
    }
    case "uint32":
    case "fixed32": {
      if (!UNSIGNED_INT_RE.test(str)) {
        return makeClientError(
          field,
          "INVALID_INTEGER",
          "err.validation.invalid_integer",
          `${getFieldLabel(field)} must be a non-negative integer.`,
        );
      }
      const n = Number(str);
      if (!Number.isSafeInteger(n) || n < 0 || n > UINT32_MAX) {
        return makeClientError(
          field,
          "OUT_OF_RANGE",
          "err.validation.out_of_range",
          `${getFieldLabel(field)} is out of unsigned 32-bit integer range.`,
        );
      }
      return null;
    }
    case "int64":
    case "sint64":
    case "sfixed64": {
      if (!SIGNED_INT_RE.test(str)) {
        return makeClientError(
          field,
          "INVALID_INTEGER",
          "err.validation.invalid_integer",
          `${getFieldLabel(field)} must be a valid integer.`,
        );
      }
      const n = BigInt(str);
      if (n < INT64_MIN || n > INT64_MAX) {
        return makeClientError(
          field,
          "OUT_OF_RANGE",
          "err.validation.out_of_range",
          `${getFieldLabel(field)} is out of 64-bit integer range.`,
        );
      }
      return null;
    }
    case "uint64":
    case "fixed64": {
      if (!UNSIGNED_INT_RE.test(str)) {
        return makeClientError(
          field,
          "INVALID_INTEGER",
          "err.validation.invalid_integer",
          `${getFieldLabel(field)} must be a non-negative integer.`,
        );
      }
      const n = BigInt(str);
      if (n < 0n || n > UINT64_MAX) {
        return makeClientError(
          field,
          "OUT_OF_RANGE",
          "err.validation.out_of_range",
          `${getFieldLabel(field)} is out of unsigned 64-bit integer range.`,
        );
      }
      return null;
    }
    case "double":
    case "float": {
      const n = Number(str);
      if (!Number.isFinite(n)) {
        return makeClientError(
          field,
          "INVALID_NUMBER",
          "err.validation.invalid_number",
          `${getFieldLabel(field)} must be a valid number.`,
        );
      }
      return null;
    }
    case "timestamp": {
      const d = new Date(str);
      if (Number.isNaN(d.getTime())) {
        return makeClientError(
          field,
          "INVALID_DATETIME",
          "err.validation.invalid_datetime",
          `${getFieldLabel(field)} must be a valid date/time.`,
        );
      }
      return null;
    }
    default:
      return null;
  }
}

export function validateFieldValue(
  field: FieldSchema,
  rawValue: unknown,
  activeOneofs?: Record<string, string>,
): FieldErrorInfo[] {
  if (field.hidden || field.readonly || !isFieldActiveInOneof(field, activeOneofs)) {
    return [];
  }

  const errors: FieldErrorInfo[] = [];

  if (field.repeated) {
    const items = Array.isArray(rawValue) ? rawValue : [];
    const nonEmptyItems =
      field.protoType === "bool"
        ? items
        : items.filter((item) => String(item ?? "").trim() !== "");

    if (field.required && nonEmptyItems.length === 0) {
      errors.push(
        makeClientError(
          field,
          "REQUIRED",
          "err.validation.required",
          `Field ${getFieldLabel(field)} is required.`,
        ),
      );
      return errors;
    }

    for (const item of items) {
      if (field.protoType !== "bool" && String(item ?? "").trim() === "") {
        continue;
      }
      const itemErr = validateScalarValue(field, item);
      if (itemErr) {
        errors.push(itemErr);
      }
    }
    return errors;
  }

  if (isDecimalField(field)) {
    const guard = guardDecimalInput(rawValue, field.name, field.required);
    if (!guard.ok) {
      errors.push(guard.error);
    }
    return errors;
  }

  if (field.required) {
    if (field.protoType === "bool") {
      if (rawValue === undefined || rawValue === null) {
        errors.push(
          makeClientError(
            field,
            "REQUIRED",
            "err.validation.required",
            `Field ${getFieldLabel(field)} is required.`,
          ),
        );
      }
    } else if (String(rawValue ?? "").trim() === "") {
      errors.push(
        makeClientError(
          field,
          "REQUIRED",
          "err.validation.required",
          `Field ${getFieldLabel(field)} is required.`,
        ),
      );
      return errors;
    }
  }

  const scalarErr = validateScalarValue(field, rawValue);
  if (scalarErr) {
    errors.push(scalarErr);
  }
  return errors;
}

export function validateFormValues(
  schema: FormSchema,
  values: Record<string, unknown>,
  activeOneofs?: Record<string, string>,
): Record<string, FieldErrorInfo[]> {
  const out: Record<string, FieldErrorInfo[]> = {};
  for (const field of schema.fields) {
    const fieldErrs = validateFieldValue(field, values[field.name], activeOneofs);
    if (fieldErrs.length > 0) {
      out[field.name] = fieldErrs;
    }
  }
  return out;
}

/**
 * Merges tenant-defined custom FieldSchema entries into a base FormSchema,
 * preserving existing base fields and sorting combined fields by `order`.
 */
export function mergeCustomFieldSchemas(
  baseSchema: FormSchema,
  customFields: FieldSchema[],
): FormSchema {
  if (!customFields || customFields.length === 0) {
    return baseSchema;
  }
  const existingNames = new Set(baseSchema.fields.map((f) => f.name));
  const merged = [...baseSchema.fields];
  for (const cf of customFields) {
    if (!existingNames.has(cf.name)) {
      existingNames.add(cf.name);
      merged.push(cf);
    }
  }
  merged.sort((a, b) => a.order - b.order);
  return {
    ...baseSchema,
    fields: merged,
  };
}

export function guardDecimalFields(
  schema: FormSchema,
  values: Record<string, unknown>,
  activeOneofs?: Record<string, string>,
): GuardDecimalResult {
  const guardedValues: Record<string, string | string[]> = {};
  const errors: Record<string, FieldErrorInfo[]> = {};

  for (const field of schema.fields) {
    if (field.hidden || field.readonly || !isDecimalField(field)) {
      continue;
    }
    if (!isFieldActiveInOneof(field, activeOneofs)) {
      continue;
    }

    const raw = values[field.name];
    if (field.repeated) {
      const items = Array.isArray(raw) ? raw : [];
      const nonEmpty = items.filter((item) => String(item ?? "").trim() !== "");
      if (field.required && nonEmpty.length === 0) {
        const res = guardDecimalInput("", field.name, true);
        if (!res.ok) {
          errors[field.name] = [res.error];
        }
        continue;
      }

      const validStrings: string[] = [];
      for (const item of nonEmpty) {
        const res = guardDecimalInput(item, field.name, true);
        if (!res.ok) {
          errors[field.name] = [...(errors[field.name] ?? []), res.error];
        } else if (res.value !== undefined) {
          validStrings.push(res.value);
        }
      }
      if (!errors[field.name] && validStrings.length > 0) {
        guardedValues[field.name] = validStrings;
      }
      continue;
    }

    const res = guardDecimalInput(raw, field.name, field.required);
    if (!res.ok) {
      errors[field.name] = [res.error];
    } else if (res.value !== undefined) {
      guardedValues[field.name] = res.value;
    }
  }

  if (Object.keys(errors).length > 0) {
    return { ok: false, errors };
  }
  return { ok: true, values: guardedValues };
}

function coerceScalarToJson(field: FieldSchema, raw: unknown): JsonValue | undefined {
  if (isDecimalField(field)) {
    const guarded = guardDecimalInput(raw, field.name, false);
    if (!guarded.ok || guarded.value === undefined) {
      return undefined;
    }
    return guarded.value;
  }

  if (field.protoType === "bool") {
    return typeof raw === "string" ? raw.trim().toLowerCase() === "true" : Boolean(raw);
  }

  const str = typeof raw === "string" ? raw.trim() : raw == null ? "" : String(raw).trim();
  if (str === "") {
    return undefined;
  }

  switch (field.protoType) {
    case "int32":
    case "sint32":
    case "sfixed32":
    case "uint32":
    case "fixed32":
    case "double":
    case "float": {
      const parsed = Number(str);
      return Number.isFinite(parsed) ? parsed : undefined;
    }
    case "int64":
    case "sint64":
    case "sfixed64":
    case "uint64":
    case "fixed64":
      return str;
    case "timestamp": {
      const parsedDate = new Date(str);
      return Number.isNaN(parsedDate.getTime()) ? undefined : parsedDate.toISOString();
    }
    default:
      return str;
  }
}

export function buildFormPayload(
  schema: FormSchema,
  values: Record<string, unknown>,
  activeOneofs?: Record<string, string>,
): JsonObject {
  const payload: JsonObject = {};

  for (const field of schema.fields) {
    // Strip hidden and readonly fields per H-4 / PRD §4 so client payloads cannot tamper with server-owned columns.
    if (field.hidden || field.readonly) {
      continue;
    }
    if (!isFieldActiveInOneof(field, activeOneofs)) {
      continue;
    }

    const key = field.jsonName || field.name;
    const raw = values[field.name];

    if (field.repeated) {
      const list = Array.isArray(raw) ? raw : [];
      const coerced: JsonValue[] = [];
      for (const item of list) {
        const converted = coerceScalarToJson(field, item);
        if (converted !== undefined) {
          coerced.push(converted);
        }
      }
      if (coerced.length > 0) {
        payload[key] = coerced;
      }
      continue;
    }

    const converted = coerceScalarToJson(field, raw);
    if (converted !== undefined) {
      payload[key] = converted;
    }
  }

  return payload;
}

export function mergeFieldErrors(
  field: FieldSchema,
  serverFieldErrors?: Record<string, FieldErrorInfo[]>,
  clientFieldErrors?: Record<string, FieldErrorInfo[]>,
): FieldErrorInfo[] {
  const out: FieldErrorInfo[] = [];
  const keys =
    field.jsonName && field.jsonName !== field.name
      ? [field.name, field.jsonName]
      : [field.name];

  for (const k of keys) {
    const cErrs = clientFieldErrors?.[k];
    if (cErrs && cErrs.length > 0) {
      out.push(...cErrs);
    }
  }

  for (const k of keys) {
    const sErrs = serverFieldErrors?.[k];
    if (sErrs && sErrs.length > 0) {
      out.push(...sErrs);
    }
  }

  return out;
}
