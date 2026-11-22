import { describe, expect, it } from "vitest";
import goldenSuite from "../../../../kernel/locale/testdata/decimal_golden.json";
import {
  addDecimal,
  divDecimal,
  formatMoney,
  fromMinorUnits,
  guardDecimalInput,
  mulDecimal,
  parseDecimal,
  roundBankers,
  roundHalfUp,
  subDecimal,
  toMinorUnits,
} from "./decimal";
import { translate } from "./i18n";

describe("decimal golden suite (Go <-> TS parity)", () => {
  it("loads all 51 golden test cases", () => {
    const total =
      goldenSuite.parse.length +
      goldenSuite.arithmetic.length +
      goldenSuite.rounding.length +
      goldenSuite.minor_units.length;
    expect(total).toBe(51);
  });

  describe("parse", () => {
    for (const tc of goldenSuite.parse) {
      it(tc.name, () => {
        if (!tc.valid) {
          expect(() => parseDecimal(tc.input)).toThrow();
          return;
        }
        const got = parseDecimal(tc.input);
        expect(got.toString()).toBe(tc.expected);
      });
    }

    it("rejects Infinity and non-numeric suffixes", () => {
      expect(() => parseDecimal("Infinity")).toThrow();
      expect(() => parseDecimal("-Infinity")).toThrow();
      expect(() => parseDecimal("12.34abc")).toThrow();
      expect(() => parseDecimal("1e5")).toThrow();
    });
  });

  describe("arithmetic", () => {
    for (const tc of goldenSuite.arithmetic) {
      it(tc.name, () => {
        const a = parseDecimal(tc.a);
        const b = parseDecimal(tc.b);
        if (tc.error) {
          expect(() => divDecimal(a, b)).toThrow();
          return;
        }
        const res =
          tc.op === "add"
            ? addDecimal(a, b)
            : tc.op === "sub"
              ? subDecimal(a, b)
              : tc.op === "mul"
                ? mulDecimal(a, b)
                : divDecimal(a, b);
        expect(res.toString()).toBe(tc.expected);
      });
    }
  });

  describe("rounding", () => {
    for (const tc of goldenSuite.rounding) {
      it(tc.name, () => {
        const input = parseDecimal(tc.input);
        const res =
          tc.mode === "HALF_UP"
            ? roundHalfUp(input, tc.places)
            : roundBankers(input, tc.places);
        expect(res.toString()).toBe(tc.expected);
      });
    }
  });

  describe("minor_units", () => {
    for (const tc of goldenSuite.minor_units) {
      it(tc.name, () => {
        const amt = parseDecimal(tc.amount);
        if (!tc.valid) {
          expect(() => toMinorUnits(amt, tc.currency)).toThrow();
          return;
        }
        const minor = toMinorUnits(amt, tc.currency);
        expect(minor).toBe(tc.minor);
        const roundTrip = fromMinorUnits(minor, tc.currency);
        expect(roundTrip.equals(amt)).toBe(true);
      });
    }

    it("supports all 12 ISO-4217 currencies and rejects unknown or overflowing amounts", () => {
      expect(toMinorUnits("1000", "JPY")).toBe(1000);
      expect(toMinorUnits("5000", "KRW")).toBe(5000);
      expect(toMinorUnits("25000", "VND")).toBe(25000);
      expect(toMinorUnits("1.234", "BHD")).toBe(1234);
      expect(toMinorUnits("1.234", "KWD")).toBe(1234);
      expect(toMinorUnits("12.34", "EUR")).toBe(1234);
      expect(toMinorUnits("12.34", "SGD")).toBe(1234);
      expect(toMinorUnits("12.34", "GBP")).toBe(1234);
      expect(toMinorUnits("12.34", "AUD")).toBe(1234);
      expect(toMinorUnits("12.34", "MYR")).toBe(1234);

      expect(() => toMinorUnits("10", "ZZZ")).toThrow();
      expect(() => fromMinorUnits(10, "ZZZ")).toThrow();
      expect(() => toMinorUnits("999999999999999999", "USD")).toThrow();
      expect(() => fromMinorUnits(1.5, "USD")).toThrow();
    });
  });

  describe("formatMoney", () => {
    it("matches Go FormatMoney output across locales and currencies", () => {
      expect(formatMoney("150000", "IDR", "id-ID")).toBe("Rp 150.000");
      expect(formatMoney("-150000", "IDR", "id-ID")).toBe("-Rp 150.000");
      expect(formatMoney("150000", "IDR", "en-US")).toBe("IDR 150,000");
      expect(formatMoney("1234.56", "USD", "en-US")).toBe("$1,234.56");
      expect(formatMoney("-1234.5", "USD", "en-US")).toBe("-$1,234.50");
      expect(formatMoney("1234.56", "USD", "id-ID")).toBe("USD 1.234,56");
      expect(formatMoney("99.995", "USD", "en-US")).toBe("$100.00");
      expect(formatMoney("1.234", "KWD", "en-US")).toBe("KWD 1.234");
      expect(formatMoney("0", "USD", "en-US")).toBe("$0.00");
    });
  });

  describe("guardDecimalInput & i18n", () => {
    it("handles required, optional, invalid, and high-precision inputs", () => {
      const reqEmpty = guardDecimalInput("   ", "estimated_cost", true);
      expect(reqEmpty.ok).toBe(false);
      if (!reqEmpty.ok) {
        expect(reqEmpty.error.code).toBe("REQUIRED");
        expect(reqEmpty.error.field).toBe("estimated_cost");
      }

      const optEmpty = guardDecimalInput("", "estimated_cost", false);
      expect(optEmpty).toEqual({ ok: true, value: undefined });

      const invalid = guardDecimalInput("12.34xyz", "estimated_cost", true);
      expect(invalid.ok).toBe(false);
      if (!invalid.ok) {
        expect(invalid.error.code).toBe("INVALID_DECIMAL");
      }

      const highPrec = guardDecimalInput("  9999999999999.987654321  ", "estimated_cost", true);
      expect(highPrec).toEqual({ ok: true, value: "9999999999999.987654321" });

      const negZero = guardDecimalInput("-0.00", "estimated_cost", false);
      expect(negZero).toEqual({ ok: true, value: "0" });
    });

    it("translates ICU plurals and interpolations in en-US and id-ID", () => {
      expect(
        translate(
          "err.integrity.reference_in_use",
          { target_entity: "org_unit", count: 1 },
          undefined,
          "en-US",
        ),
      ).toBe("org_unit cannot be deleted because it is referenced by 1 other record.");

      expect(
        translate(
          "err.integrity.reference_in_use",
          { target_entity: "org_unit", count: 3 },
          undefined,
          "id-ID",
        ),
      ).toBe("org_unit tidak dapat dihapus karena masih direferensikan oleh 3 entitas lain.");

      expect(translate("unknown.key", {}, "Fallback message", "id-ID")).toBe("Fallback message");
    });
  });
});
