package locale

import (
	"fmt"
	"strings"

	errv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/err/v1"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/shopspring/decimal"
)

const defaultDivisionPrecision int32 = 16

type currencyMeta struct {
	scale    int32
	symbolEN string
	symbolID string
}

var currencyCatalog = map[string]currencyMeta{
	"IDR": {scale: 0, symbolEN: "IDR ", symbolID: "Rp "},
	"USD": {scale: 2, symbolEN: "$", symbolID: "USD "},
	"EUR": {scale: 2, symbolEN: "€", symbolID: "EUR "},
	"SGD": {scale: 2, symbolEN: "S$", symbolID: "SGD "},
	"GBP": {scale: 2, symbolEN: "£", symbolID: "GBP "},
	"AUD": {scale: 2, symbolEN: "A$", symbolID: "AUD "},
	"MYR": {scale: 2, symbolEN: "RM", symbolID: "MYR "},
	"JPY": {scale: 0, symbolEN: "¥", symbolID: "JPY "},
	"KRW": {scale: 0, symbolEN: "₩", symbolID: "KRW "},
	"VND": {scale: 0, symbolEN: "₫", symbolID: "VND "},
	"BHD": {scale: 3, symbolEN: "BHD ", symbolID: "BHD "},
	"KWD": {scale: 3, symbolEN: "KWD ", symbolID: "KWD "},
}

// ParseDecimal parses a decimal string strictly using shopspring/decimal.
func ParseDecimal(raw string) (decimal.Decimal, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return decimal.Zero, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   "amount",
			Code:    "REQUIRED",
			I18NKey: "err.validation.required",
		})
	}
	d, err := decimal.NewFromString(trimmed)
	if err != nil {
		return decimal.Zero, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   "amount",
			Code:    "INVALID_DECIMAL",
			I18NKey: "err.validation.invalid_decimal",
		}).WithCause(err)
	}
	if d.IsZero() {
		return decimal.Zero, nil
	}
	return d, nil
}

// Add returns a + b.
func Add(a, b decimal.Decimal) decimal.Decimal {
	return a.Add(b)
}

// Sub returns a - b.
func Sub(a, b decimal.Decimal) decimal.Decimal {
	return a.Sub(b)
}

// Mul returns a * b.
func Mul(a, b decimal.Decimal) decimal.Decimal {
	return a.Mul(b)
}

// Div returns a / b rounded to 16 decimal places, rejecting division by zero safely without panicking.
func Div(a, b decimal.Decimal) (decimal.Decimal, error) {
	if b.IsZero() {
		return decimal.Zero, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   "divisor",
			Code:    "DIVISION_BY_ZERO",
			I18NKey: "err.validation.division_by_zero",
		})
	}
	res := a.DivRound(b, defaultDivisionPrecision)
	if res.IsZero() {
		return decimal.Zero, nil
	}
	return res, nil
}

// RoundHalfUp rounds d to places fractional digits using HALF_UP (half away from zero),
// matching decimal.js Decimal.ROUND_HALF_UP.
func RoundHalfUp(d decimal.Decimal, places int32) decimal.Decimal {
	res := d.Round(places)
	if res.IsZero() {
		return decimal.Zero
	}
	return res
}

// RoundBankers rounds d to places fractional digits using HALF_EVEN (banker's rounding),
// matching decimal.js Decimal.ROUND_HALF_EVEN.
func RoundBankers(d decimal.Decimal, places int32) decimal.Decimal {
	res := d.RoundBank(places)
	if res.IsZero() {
		return decimal.Zero
	}
	return res
}

// CurrencyScale returns the ISO-4217 minor unit decimal scale for currencyCode.
func CurrencyScale(currencyCode string) (int32, error) {
	meta, err := lookupCurrency(currencyCode)
	if err != nil {
		return 0, err
	}
	return meta.scale, nil
}

// ToMinorUnits converts a decimal major-unit amount into exact int64 minor units (e.g. cents for USD, rupiah for IDR).
// Amounts with sub-minor fractional digits or exceeding int64 bounds are rejected rather than silently truncated.
func ToMinorUnits(amount decimal.Decimal, currencyCode string) (int64, error) {
	meta, err := lookupCurrency(currencyCode)
	if err != nil {
		return 0, err
	}
	shifted := amount.Shift(meta.scale)
	if !shifted.IsInteger() {
		return 0, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   "amount",
			Code:    "PRECISION_EXCEEDED",
			I18NKey: "err.validation.precision_exceeded",
			Params: map[string]string{
				"currency": strings.ToUpper(strings.TrimSpace(currencyCode)),
				"scale":    fmt.Sprintf("%d", meta.scale),
			},
		})
	}
	bi := shifted.BigInt()
	if !bi.IsInt64() {
		return 0, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   "amount",
			Code:    "OUT_OF_RANGE",
			I18NKey: "err.validation.out_of_range",
		})
	}
	return bi.Int64(), nil
}

// FromMinorUnits converts an int64 minor-unit amount back into a major-unit decimal.Decimal.
func FromMinorUnits(minor int64, currencyCode string) (decimal.Decimal, error) {
	meta, err := lookupCurrency(currencyCode)
	if err != nil {
		return decimal.Zero, err
	}
	if minor == 0 {
		return decimal.Zero, nil
	}
	return decimal.New(minor, -meta.scale), nil
}

// FormatMoney formats amount for currencyCode according to localeTag ("id-ID" or "en-US" fallback).
func FormatMoney(amount decimal.Decimal, currencyCode, localeTag string) (string, error) {
	meta, err := lookupCurrency(currencyCode)
	if err != nil {
		return "", err
	}

	rounded := RoundHalfUp(amount, meta.scale)
	isNeg := rounded.IsNegative()
	absFixed := rounded.Abs().StringFixed(meta.scale)

	intPart, fracPart, hasFrac := strings.Cut(absFixed, ".")
	lang := resolvedLanguage(localeTag)

	thousandsSep, decimalSep, symbol := ",", ".", meta.symbolEN
	if lang == "id" {
		thousandsSep, decimalSep, symbol = ".", ",", meta.symbolID
	}

	grouped := insertThousandsSep(intPart, thousandsSep)
	numStr := grouped
	if hasFrac && meta.scale > 0 {
		numStr += decimalSep + fracPart
	}

	if isNeg {
		return "-" + symbol + numStr, nil
	}
	return symbol + numStr, nil
}

func lookupCurrency(currencyCode string) (currencyMeta, error) {
	code := strings.ToUpper(strings.TrimSpace(currencyCode))
	meta, ok := currencyCatalog[code]
	if !ok {
		return currencyMeta{}, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   "currency_code",
			Code:    "UNSUPPORTED_CURRENCY",
			I18NKey: "err.validation.unsupported_currency",
		})
	}
	return meta, nil
}

func resolvedLanguage(localeTag string) string {
	for _, candidate := range localeFallbackChain(localeTag) {
		norm := normalizeLocaleKey(candidate)
		if norm == "id" || strings.HasPrefix(norm, "id-") {
			return "id"
		}
		if norm == "en" || strings.HasPrefix(norm, "en-") {
			return "en"
		}
	}
	return "en"
}

func insertThousandsSep(digits, sep string) string {
	n := len(digits)
	if n <= 3 {
		return digits
	}
	var b strings.Builder
	b.Grow(n + (n-1)/3)
	rem := n % 3
	if rem > 0 {
		b.WriteString(digits[:rem])
		b.WriteString(sep)
	}
	for i := rem; i < n; i += 3 {
		if i > rem {
			b.WriteString(sep)
		}
		b.WriteString(digits[i : i+3])
	}
	return b.String()
}
