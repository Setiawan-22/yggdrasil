package locale_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/Setiawan-22/yggdrasil/kernel/locale"
	"github.com/shopspring/decimal"
)

type decimalGoldenSuite struct {
	Version    int                  `json:"version"`
	Parse      []parseGoldenCase    `json:"parse"`
	Arithmetic []arithGoldenCase    `json:"arithmetic"`
	Rounding   []roundingGoldenCase `json:"rounding"`
	MinorUnits []minorGoldenCase    `json:"minor_units"`
}

type parseGoldenCase struct {
	Name     string `json:"name"`
	Input    string `json:"input"`
	Expected string `json:"expected"`
	Valid    bool   `json:"valid"`
}

type arithGoldenCase struct {
	Name     string `json:"name"`
	Op       string `json:"op"`
	A        string `json:"a"`
	B        string `json:"b"`
	Expected string `json:"expected"`
	Error    bool   `json:"error"`
}

type roundingGoldenCase struct {
	Name     string `json:"name"`
	Mode     string `json:"mode"`
	Input    string `json:"input"`
	Places   int32  `json:"places"`
	Expected string `json:"expected"`
}

type minorGoldenCase struct {
	Name     string `json:"name"`
	Currency string `json:"currency"`
	Amount   string `json:"amount"`
	Minor    int64  `json:"minor"`
	Valid    bool   `json:"valid"`
}

func TestDecimalGoldenJSON(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "decimal_golden.json"))
	if err != nil {
		t.Fatalf("read golden json: %v", err)
	}
	var suite decimalGoldenSuite
	if err := json.Unmarshal(raw, &suite); err != nil {
		t.Fatalf("unmarshal golden json: %v", err)
	}

	for _, tc := range suite.Parse {
		t.Run("parse/"+tc.Name, func(t *testing.T) {
			d, err := locale.ParseDecimal(tc.Input)
			if !tc.Valid {
				if err == nil {
					t.Fatalf("ParseDecimal(%q) succeeded (%s), want error", tc.Input, d)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseDecimal(%q) unexpected error: %v", tc.Input, err)
			}
			if d.String() != tc.Expected {
				t.Fatalf("ParseDecimal(%q).String() = %q, want %q", tc.Input, d.String(), tc.Expected)
			}
		})
	}

	for _, tc := range suite.Arithmetic {
		t.Run("arithmetic/"+tc.Name, func(t *testing.T) {
			a, err := locale.ParseDecimal(tc.A)
			if err != nil {
				t.Fatalf("parse a: %v", err)
			}
			b, err := locale.ParseDecimal(tc.B)
			if err != nil {
				t.Fatalf("parse b: %v", err)
			}

			var res decimal.Decimal
			var opErr error
			switch tc.Op {
			case "add":
				res = locale.Add(a, b)
			case "sub":
				res = locale.Sub(a, b)
			case "mul":
				res = locale.Mul(a, b)
			case "div":
				res, opErr = locale.Div(a, b)
			default:
				t.Fatalf("unknown op %q", tc.Op)
			}

			if tc.Error {
				if opErr == nil {
					t.Fatalf("expected error for %s(%s, %s), got %s", tc.Op, tc.A, tc.B, res)
				}
				return
			}
			if opErr != nil {
				t.Fatalf("unexpected error: %v", opErr)
			}
			want, err := locale.ParseDecimal(tc.Expected)
			if err != nil {
				t.Fatalf("parse expected: %v", err)
			}
			if !res.Equal(want) || res.String() != tc.Expected {
				t.Fatalf("%s(%s, %s) = %q, want %q", tc.Op, tc.A, tc.B, res.String(), tc.Expected)
			}
		})
	}

	for _, tc := range suite.Rounding {
		t.Run("rounding/"+tc.Name, func(t *testing.T) {
			in, err := locale.ParseDecimal(tc.Input)
			if err != nil {
				t.Fatalf("parse input: %v", err)
			}
			var got decimal.Decimal
			switch tc.Mode {
			case "HALF_UP":
				got = locale.RoundHalfUp(in, tc.Places)
			case "HALF_EVEN":
				got = locale.RoundBankers(in, tc.Places)
			default:
				t.Fatalf("unknown mode %q", tc.Mode)
			}
			if got.String() != tc.Expected {
				t.Fatalf("%s(%s, %d) = %q, want %q", tc.Mode, tc.Input, tc.Places, got.String(), tc.Expected)
			}
		})
	}

	for _, tc := range suite.MinorUnits {
		t.Run("minor_units/"+tc.Name, func(t *testing.T) {
			amt, err := locale.ParseDecimal(tc.Amount)
			if err != nil {
				t.Fatalf("parse amount: %v", err)
			}
			minor, err := locale.ToMinorUnits(amt, tc.Currency)
			if !tc.Valid {
				if err == nil {
					t.Fatalf("ToMinorUnits(%s, %s) succeeded (%d), want error", tc.Amount, tc.Currency, minor)
				}
				return
			}
			if err != nil {
				t.Fatalf("ToMinorUnits(%s, %s) unexpected error: %v", tc.Amount, tc.Currency, err)
			}
			if minor != tc.Minor {
				t.Fatalf("ToMinorUnits(%s, %s) = %d, want %d", tc.Amount, tc.Currency, minor, tc.Minor)
			}

			roundTrip, err := locale.FromMinorUnits(minor, tc.Currency)
			if err != nil {
				t.Fatalf("FromMinorUnits(%d, %s): %v", minor, tc.Currency, err)
			}
			if !roundTrip.Equal(amt) {
				t.Fatalf("FromMinorUnits(%d, %s) = %s, want %s", minor, tc.Currency, roundTrip, amt)
			}
		})
	}
}

func TestFormatMoneyAndEdgeCases(t *testing.T) {
	cases := []struct {
		amount   string
		currency string
		locale   string
		want     string
	}{
		{"150000", "IDR", "id-ID", "Rp 150.000"},
		{"-150000", "IDR", "id-ID", "-Rp 150.000"},
		{"150000", "IDR", "en-US", "IDR 150,000"},
		{"1234.56", "USD", "en-US", "$1,234.56"},
		{"-1234.5", "USD", "en-US", "-$1,234.50"},
		{"1234.56", "USD", "id-ID", "USD 1.234,56"},
		{"99.995", "USD", "en-US", "$100.00"},
		{"1.234", "KWD", "en-US", "KWD 1.234"},
		{"0", "USD", "en-US", "$0.00"},
	}

	for _, tc := range cases {
		d, err := locale.ParseDecimal(tc.amount)
		if err != nil {
			t.Fatalf("ParseDecimal(%q): %v", tc.amount, err)
		}
		got, err := locale.FormatMoney(d, tc.currency, tc.locale)
		if err != nil {
			t.Fatalf("FormatMoney(%s, %s, %s): %v", tc.amount, tc.currency, tc.locale, err)
		}
		if got != tc.want {
			t.Fatalf("FormatMoney(%s, %s, %s) = %q, want %q", tc.amount, tc.currency, tc.locale, got, tc.want)
		}
	}

	// Reject unsupported currency & int64 overflow
	if _, err := locale.CurrencyScale("ZZZ"); err == nil {
		t.Fatal("CurrencyScale(ZZZ) expected error")
	}
	if _, err := locale.FromMinorUnits(100, "ZZZ"); err == nil {
		t.Fatal("FromMinorUnits(ZZZ) expected error")
	}
	if _, err := locale.FormatMoney(decimal.NewFromInt(10), "ZZZ", "en-US"); err == nil {
		t.Fatal("FormatMoney(ZZZ) expected error")
	}
	huge, _ := locale.ParseDecimal("999999999999999999999")
	if _, err := locale.ToMinorUnits(huge, "USD"); err == nil {
		t.Fatal("ToMinorUnits overflow expected error")
	}
}
