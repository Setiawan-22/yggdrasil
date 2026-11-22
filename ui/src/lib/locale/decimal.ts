import Decimal from "decimal.js";
import type { FieldErrorInfo } from "../contracts";
import { translate } from "./i18n";

// Prevent precision truncation and scientific notation on arbitrary-precision finance amounts.
Decimal.set({
  precision: 64,
  toExpNeg: -30,
  toExpPos: 40,
});

const STRICT_DECIMAL_RE = /^[+-]?(?:\d+\.?\d*|\.\d+)$/;
const DIVISION_PRECISION = 16;

interface CurrencyMeta {
  scale: number;
  symbolEN: string;
  symbolID: string;
}

const CURRENCY_CATALOG: Record<string, CurrencyMeta> = {
  IDR: { scale: 0, symbolEN: "IDR ", symbolID: "Rp " },
  USD: { scale: 2, symbolEN: "$", symbolID: "USD " },
  EUR: { scale: 2, symbolEN: "€", symbolID: "EUR " },
  SGD: { scale: 2, symbolEN: "S$", symbolID: "SGD " },
  GBP: { scale: 2, symbolEN: "£", symbolID: "GBP " },
  AUD: { scale: 2, symbolEN: "A$", symbolID: "AUD " },
  MYR: { scale: 2, symbolEN: "RM", symbolID: "MYR " },
  JPY: { scale: 0, symbolEN: "¥", symbolID: "JPY " },
  KRW: { scale: 0, symbolEN: "₩", symbolID: "KRW " },
  VND: { scale: 0, symbolEN: "₫", symbolID: "VND " },
  BHD: { scale: 3, symbolEN: "BHD ", symbolID: "BHD " },
  KWD: { scale: 3, symbolEN: "KWD ", symbolID: "KWD " },
};

function normalizeZero(d: Decimal): Decimal {
  return d.isZero() ? new Decimal(0) : d;
}

function toDecimal(val: Decimal | string): Decimal {
  return typeof val === "string" ? parseDecimal(val) : normalizeZero(val);
}

function lookupCurrency(currencyCode: string): CurrencyMeta {
  const code = currencyCode.trim().toUpperCase();
  const meta = CURRENCY_CATALOG[code];
  if (!meta) {
    throw new Error(`Unsupported currency: ${currencyCode}`);
  }
  return meta;
}

/**
 * Strictly parses a decimal string matching `/^[+-]?(?:\d+\.?\d*|\.\d+)$/` after trim,
 * rejecting empty strings, alpha values, NaN, and Infinity, and normalizing `-0` to `0`.
 */
export function parseDecimal(raw: string): Decimal {
  if (typeof raw !== "string") {
    throw new Error("Invalid decimal input: expected string");
  }
  const trimmed = raw.trim();
  if (!trimmed || !STRICT_DECIMAL_RE.test(trimmed)) {
    throw new Error(`Invalid decimal string: ${raw}`);
  }
  const parsed = new Decimal(trimmed);
  if (!parsed.isFinite()) {
    throw new Error(`Non-finite decimal string: ${raw}`);
  }
  return normalizeZero(parsed);
}

export function addDecimal(a: Decimal | string, b: Decimal | string): Decimal {
  return normalizeZero(toDecimal(a).plus(toDecimal(b)));
}

export function subDecimal(a: Decimal | string, b: Decimal | string): Decimal {
  return normalizeZero(toDecimal(a).minus(toDecimal(b)));
}

export function mulDecimal(a: Decimal | string, b: Decimal | string): Decimal {
  return normalizeZero(toDecimal(a).times(toDecimal(b)));
}

/**
 * Divides a by b rounded to 16 fractional digits using ROUND_HALF_UP, rejecting division by zero.
 */
export function divDecimal(a: Decimal | string, b: Decimal | string): Decimal {
  const lhs = toDecimal(a);
  const rhs = toDecimal(b);
  if (rhs.isZero()) {
    throw new Error("Division by zero");
  }
  return normalizeZero(lhs.div(rhs).toDecimalPlaces(DIVISION_PRECISION, Decimal.ROUND_HALF_UP));
}

/**
 * Rounds d to `places` fractional digits using HALF_UP (half away from zero),
 * matching Go shopspring/decimal Round().
 */
export function roundHalfUp(d: Decimal | string, places: number): Decimal {
  return normalizeZero(toDecimal(d).toDecimalPlaces(places, Decimal.ROUND_HALF_UP));
}

/**
 * Rounds d to `places` fractional digits using HALF_EVEN (banker's rounding),
 * matching Go shopspring/decimal RoundBank().
 */
export function roundBankers(d: Decimal | string, places: number): Decimal {
  return normalizeZero(toDecimal(d).toDecimalPlaces(places, Decimal.ROUND_HALF_EVEN));
}

/**
 * Converts a major-unit decimal amount to integer minor units for the given ISO-4217 currency.
 * Rejects sub-minor fractional digits and values outside JS safe integer bounds.
 */
export function toMinorUnits(amount: Decimal | string, currencyCode: string): number {
  const meta = lookupCurrency(currencyCode);
  const d = toDecimal(amount);
  const shifted = d.times(Decimal.pow(10, meta.scale));
  if (!shifted.isInteger()) {
    throw new Error(`Amount ${d.toString()} exceeds minor unit precision (${meta.scale}) for ${currencyCode}`);
  }
  const minor = shifted.toNumber();
  if (!Number.isSafeInteger(minor)) {
    throw new Error(`Amount ${d.toString()} exceeds safe integer bounds for ${currencyCode}`);
  }
  return minor === 0 ? 0 : minor;
}

/**
 * Converts integer minor units back into a major-unit Decimal for the given ISO-4217 currency.
 */
export function fromMinorUnits(minor: number, currencyCode: string): Decimal {
  const meta = lookupCurrency(currencyCode);
  if (!Number.isSafeInteger(minor)) {
    throw new Error(`Minor units must be a safe integer: ${minor}`);
  }
  if (minor === 0) {
    return new Decimal(0);
  }
  return normalizeZero(new Decimal(minor).div(Decimal.pow(10, meta.scale)));
}

function insertThousandsSep(digits: string, sep: string): string {
  if (digits.length <= 3) return digits;
  const rem = digits.length % 3;
  const parts: string[] = [];
  if (rem > 0) {
    parts.push(digits.slice(0, rem));
  }
  for (let i = rem; i < digits.length; i += 3) {
    parts.push(digits.slice(i, i + 3));
  }
  return parts.join(sep);
}

function isIndonesianLocale(localeTag?: string): boolean {
  if (!localeTag) return false;
  const norm = localeTag.trim().replaceAll("_", "-").toLowerCase();
  return norm === "id" || norm.startsWith("id-");
}

/**
 * Formats an amount for currencyCode according to localeTag ("id-ID" or "en-US" default),
 * matching kernel/locale/decimal.go formatting output byte-for-byte.
 */
export function formatMoney(
  amount: Decimal | string,
  currencyCode: string,
  localeTag = "en-US",
): string {
  const meta = lookupCurrency(currencyCode);
  const rounded = roundHalfUp(amount, meta.scale);
  const isNeg = rounded.isNegative();
  const absFixed = rounded.abs().toFixed(meta.scale);
  const [intPart, fracPart] = absFixed.split(".");

  const idLocale = isIndonesianLocale(localeTag);
  const thousandsSep = idLocale ? "." : ",";
  const decimalSep = idLocale ? "," : ".";
  const symbol = idLocale ? meta.symbolID : meta.symbolEN;

  const grouped = insertThousandsSep(intPart, thousandsSep);
  const numStr = meta.scale > 0 && fracPart !== undefined ? `${grouped}${decimalSep}${fracPart}` : grouped;

  return isNeg ? `-${symbol}${numStr}` : `${symbol}${numStr}`;
}

export type DecimalGuardResult =
  | { ok: true; value?: string }
  | { ok: false; error: FieldErrorInfo };

/**
 * Validates form input for decimal fields before RPC submission, preserving exact
 * arbitrary-precision string representations.
 */
export function guardDecimalInput(
  raw: unknown,
  fieldName: string,
  required: boolean,
): DecimalGuardResult {
  if (raw === undefined || raw === null) {
    if (required) {
      return {
        ok: false,
        error: {
          field: fieldName,
          code: "REQUIRED",
          i18nKey: "err.validation.required",
          params: { field: fieldName },
          message: translate("err.validation.required", { field: fieldName }),
        },
      };
    }
    return { ok: true, value: undefined };
  }

  let candidate: string;
  if (typeof raw === "string") {
    candidate = raw.trim();
    if (candidate === "") {
      if (required) {
        return {
          ok: false,
          error: {
            field: fieldName,
            code: "REQUIRED",
            i18nKey: "err.validation.required",
            params: { field: fieldName },
            message: translate("err.validation.required", { field: fieldName }),
          },
        };
      }
      return { ok: true, value: undefined };
    }
  } else if (typeof raw === "number") {
    if (!Number.isFinite(raw)) {
      return {
        ok: false,
        error: {
          field: fieldName,
          code: "INVALID_DECIMAL",
          i18nKey: "err.validation.invalid_decimal",
          params: { field: fieldName },
          message: translate("err.validation.invalid_decimal", { field: fieldName }),
        },
      };
    }
    candidate = String(raw);
  } else if (raw instanceof Decimal) {
    if (!raw.isFinite()) {
      return {
        ok: false,
        error: {
          field: fieldName,
          code: "INVALID_DECIMAL",
          i18nKey: "err.validation.invalid_decimal",
          params: { field: fieldName },
          message: translate("err.validation.invalid_decimal", { field: fieldName }),
        },
      };
    }
    candidate = normalizeZero(raw).toString();
  } else {
    return {
      ok: false,
      error: {
        field: fieldName,
        code: "INVALID_DECIMAL",
        i18nKey: "err.validation.invalid_decimal",
        params: { field: fieldName },
        message: translate("err.validation.invalid_decimal", { field: fieldName }),
      },
    };
  }

  try {
    const parsed = parseDecimal(candidate);
    return { ok: true, value: parsed.toString() };
  } catch {
    return {
      ok: false,
      error: {
        field: fieldName,
        code: "INVALID_DECIMAL",
        i18nKey: "err.validation.invalid_decimal",
        params: { field: fieldName },
        message: translate("err.validation.invalid_decimal", { field: fieldName }),
      },
    };
  }
}
