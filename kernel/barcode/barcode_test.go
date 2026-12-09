package barcode

import (
	"bytes"
	"errors"
	"image/png"
	"strings"
	"testing"

	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
)

func TestRenderAllFormatsSVGAndPNG(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		format  Format
		content string
		opts    Options
		wantW   int
		wantH   int
	}{
		{
			name:    "code128 default",
			format:  FormatCode128,
			content: "YGG-2026-0001",
			wantW:   default1DWidth + 2*defaultMargin,
			wantH:   default1DHeight + 2*defaultMargin,
		},
		{
			name:    "ean13 valid 13 digits",
			format:  FormatEAN13,
			content: "5901234123457",
			opts:    Options{Width: 280, Height: 90, Margin: 12},
			wantW:   280 + 24,
			wantH:   90 + 24,
		},
		{
			name:    "ean13 valid 12 digits",
			format:  FormatEAN13,
			content: "590123412345",
			wantW:   default1DWidth + 2*defaultMargin,
			wantH:   default1DHeight + 2*defaultMargin,
		},
		{
			name:    "ean8 valid 8 digits",
			format:  FormatEAN8,
			content: "96385074",
			wantW:   default1DWidth + 2*defaultMargin,
			wantH:   default1DHeight + 2*defaultMargin,
		},
		{
			name:    "code39 uppercase",
			format:  FormatCode39,
			content: "INV-0042/A",
			wantW:   default1DWidth + 2*defaultMargin,
			wantH:   default1DHeight + 2*defaultMargin,
		},
		{
			name:    "qr utf8",
			format:  FormatQR,
			content: "https://yggdrasil.example/tickets/42?lang=id",
			opts:    Options{Width: 200, Margin: 8},
			wantW:   200 + 16,
			wantH:   200 + 16,
		},
		{
			name:    "datamatrix",
			format:  FormatDataMatrix,
			content: "SN:YGG-DM-998877",
			wantW:   default2DSize + 2*defaultMargin,
			wantH:   default2DSize + 2*defaultMargin,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			svg1, err := RenderSVG(tc.format, tc.content, tc.opts)
			if err != nil {
				t.Fatalf("RenderSVG(%s): %v", tc.format, err)
			}
			svg2, err := RenderSVG(tc.format, tc.content, tc.opts)
			if err != nil {
				t.Fatalf("RenderSVG(%s) second call: %v", tc.format, err)
			}
			if !bytes.Equal(svg1, svg2) {
				t.Fatalf("RenderSVG(%s) is not deterministic", tc.format)
			}
			svgStr := string(svg1)
			if !strings.HasPrefix(svgStr, "<svg ") || !strings.HasSuffix(svgStr, "</svg>") {
				t.Fatalf("unexpected SVG envelope for %s", tc.format)
			}
			if !strings.Contains(svgStr, "<rect ") {
				t.Fatalf("SVG for %s missing <rect> elements", tc.format)
			}

			png1, err := RenderPNG(tc.format, tc.content, tc.opts)
			if err != nil {
				t.Fatalf("RenderPNG(%s): %v", tc.format, err)
			}
			png2, err := RenderPNG(tc.format, tc.content, tc.opts)
			if err != nil {
				t.Fatalf("RenderPNG(%s) second call: %v", tc.format, err)
			}
			if !bytes.Equal(png1, png2) {
				t.Fatalf("RenderPNG(%s) is not deterministic", tc.format)
			}

			cfg, err := png.DecodeConfig(bytes.NewReader(png1))
			if err != nil {
				t.Fatalf("png.DecodeConfig(%s): %v", tc.format, err)
			}
			if cfg.Width != tc.wantW || cfg.Height != tc.wantH {
				t.Fatalf("PNG dimensions = %dx%d, want %dx%d", cfg.Width, cfg.Height, tc.wantW, tc.wantH)
			}
		})
	}
}

func TestRenderValidationErrors(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		format    Format
		content   string
		opts      Options
		wantField string
	}{
		{
			name:      "unsupported format",
			format:    Format("pdf417"),
			content:   "12345",
			wantField: "format",
		},
		{
			name:      "empty content",
			format:    FormatQR,
			content:   "",
			wantField: "content",
		},
		{
			name:      "oversized content",
			format:    FormatQR,
			content:   strings.Repeat("A", maxContentLen+1),
			wantField: "content",
		},
		{
			name:      "ean13 wrong length",
			format:    FormatEAN13,
			content:   "12345",
			wantField: "content",
		},
		{
			name:      "ean13 non-digit",
			format:    FormatEAN13,
			content:   "590123412345A",
			wantField: "content",
		},
		{
			name:      "ean13 bad check digit",
			format:    FormatEAN13,
			content:   "5901234123450",
			wantField: "content",
		},
		{
			name:      "ean8 wrong length",
			format:    FormatEAN8,
			content:   "123456",
			wantField: "content",
		},
		{
			name:      "ean8 bad check digit",
			format:    FormatEAN8,
			content:   "96385070",
			wantField: "content",
		},
		{
			name:      "code39 lowercase rejected",
			format:    FormatCode39,
			content:   "abc123",
			wantField: "content",
		},
		{
			name:      "code128 non-ascii rejected",
			format:    FormatCode128,
			content:   "HELLO-€",
			wantField: "content",
		},
		{
			name:      "negative width",
			format:    FormatQR,
			content:   "OK",
			opts:      Options{Width: -1},
			wantField: "width",
		},
		{
			name:      "excessive height",
			format:    FormatQR,
			content:   "OK",
			opts:      Options{Height: maxDimension + 1},
			wantField: "height",
		},
		{
			name:      "excessive margin",
			format:    FormatQR,
			content:   "OK",
			opts:      Options{Margin: maxMargin + 1},
			wantField: "margin",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			for _, fn := range []func(Format, string, Options) ([]byte, error){RenderSVG, RenderPNG} {
				_, err := fn(tc.format, tc.content, tc.opts)
				if err == nil {
					t.Fatalf("expected validation error, got nil")
				}
				var contractErr *errcontract.Error
				if !errors.As(err, &contractErr) {
					t.Fatalf("expected *errcontract.Error, got %T: %v", err, err)
				}
				if contractErr.Code != "VALIDATION_FAILED" {
					t.Fatalf("Code = %q, want VALIDATION_FAILED", contractErr.Code)
				}
				if len(contractErr.FieldErrors) == 0 || contractErr.FieldErrors[0].Field != tc.wantField {
					t.Fatalf("FieldErrors = %+v, want field %q", contractErr.FieldErrors, tc.wantField)
				}
			}
		})
	}
}
