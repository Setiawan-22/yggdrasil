package barcode

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"strconv"
	"strings"

	errv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/err/v1"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/boombuler/barcode"
	"github.com/boombuler/barcode/code128"
	"github.com/boombuler/barcode/code39"
	"github.com/boombuler/barcode/datamatrix"
	"github.com/boombuler/barcode/ean"
	"github.com/boombuler/barcode/qr"
)

// Format identifies a supported 1D or 2D barcode symbology.
type Format string

const (
	FormatCode128    Format = "code128"
	FormatEAN13      Format = "ean13"
	FormatEAN8       Format = "ean8"
	FormatCode39     Format = "code39"
	FormatQR         Format = "qr"
	FormatDataMatrix Format = "datamatrix"
)

const (
	default1DWidth  = 320
	default1DHeight = 100
	default2DSize   = 256
	defaultMargin   = 10
	maxDimension    = 4096
	maxMargin       = 256
	maxContentLen   = 4096
)

// Options configures rendered barcode dimensions and quiet-zone margin (in pixels).
type Options struct {
	Width  int
	Height int
	Margin int
}

// Valid reports whether f is a supported barcode format.
func (f Format) Valid() bool {
	switch f {
	case FormatCode128, FormatEAN13, FormatEAN8, FormatCode39, FormatQR, FormatDataMatrix:
		return true
	default:
		return false
	}
}

func (f Format) is2D() bool {
	return f == FormatQR || f == FormatDataMatrix
}

// RenderSVG encodes content in the requested barcode format and renders a deterministic SVG document.
func RenderSVG(format Format, content string, opts Options) ([]byte, error) {
	bc, w, h, margin, err := prepare(format, content, opts)
	if err != nil {
		return nil, err
	}

	bounds := bc.Bounds()
	cols := bounds.Dx()
	rows := bounds.Dy()
	if cols <= 0 || rows <= 0 {
		return nil, errcontract.Internal(fmt.Errorf("barcode: empty matrix for format %s", format))
	}

	totalW := w + 2*margin
	totalH := h + 2*margin
	scaleX := float64(w) / float64(cols)
	scaleY := float64(h) / float64(rows)

	var buf bytes.Buffer
	buf.Grow(cols * rows * 16)
	fmt.Fprintf(&buf,
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %d %d" width="%d" height="%d" shape-rendering="crispEdges">`,
		totalW, totalH, totalW, totalH,
	)
	fmt.Fprintf(&buf, `<rect width="%d" height="%d" fill="#ffffff"/>`, totalW, totalH)
	buf.WriteString(`<g fill="#000000">`)

	for y := range rows {
		py := float64(margin) + float64(y)*scaleY
		runStart := -1
		for x := range cols {
			dark := isDark(bc.At(bounds.Min.X+x, bounds.Min.Y+y))
			if dark && runStart < 0 {
				runStart = x
				continue
			}
			if !dark && runStart >= 0 {
				writeSVGRect(&buf, float64(margin)+float64(runStart)*scaleX, py, float64(x-runStart)*scaleX, scaleY)
				runStart = -1
			}
		}
		if runStart >= 0 {
			writeSVGRect(&buf, float64(margin)+float64(runStart)*scaleX, py, float64(cols-runStart)*scaleX, scaleY)
		}
	}

	buf.WriteString(`</g></svg>`)
	return buf.Bytes(), nil
}

// RenderPNG encodes content in the requested barcode format and renders a deterministic PNG image.
func RenderPNG(format Format, content string, opts Options) ([]byte, error) {
	bc, w, h, margin, err := prepare(format, content, opts)
	if err != nil {
		return nil, err
	}

	bounds := bc.Bounds()
	cols := bounds.Dx()
	rows := bounds.Dy()
	if cols <= 0 || rows <= 0 {
		return nil, errcontract.Internal(fmt.Errorf("barcode: empty matrix for format %s", format))
	}

	totalW := w + 2*margin
	totalH := h + 2*margin

	img := image.NewGray(image.Rect(0, 0, totalW, totalH))
	for i := range img.Pix {
		img.Pix[i] = 0xff
	}

	black := color.Gray{Y: 0x00}
	for py := range h {
		sy := bounds.Min.Y + (py*rows)/h
		for px := range w {
			sx := bounds.Min.X + (px*cols)/w
			if isDark(bc.At(sx, sy)) {
				img.SetGray(margin+px, margin+py, black)
			}
		}
	}

	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, errcontract.Internal(fmt.Errorf("barcode: encode png: %w", err))
	}
	return buf.Bytes(), nil
}

func prepare(format Format, content string, opts Options) (barcode.Barcode, int, int, int, error) {
	f := Format(strings.ToLower(strings.TrimSpace(string(format))))
	if !f.Valid() {
		return nil, 0, 0, 0, validationErr("format", "err.barcode.unsupported_format", "unsupported barcode format")
	}

	w, h, margin, err := resolveDimensions(f, opts)
	if err != nil {
		return nil, 0, 0, 0, err
	}

	if err := validateContent(f, content); err != nil {
		return nil, 0, 0, 0, err
	}

	bc, err := encode(f, content)
	if err != nil {
		return nil, 0, 0, 0, validationErr("content", "err.barcode.invalid_content", err.Error())
	}
	return bc, w, h, margin, nil
}

func resolveDimensions(f Format, opts Options) (int, int, int, error) {
	if opts.Width < 0 || opts.Width > maxDimension {
		return 0, 0, 0, validationErr("width", "err.barcode.invalid_dimensions", "width must be between 0 and 4096")
	}
	if opts.Height < 0 || opts.Height > maxDimension {
		return 0, 0, 0, validationErr("height", "err.barcode.invalid_dimensions", "height must be between 0 and 4096")
	}
	if opts.Margin < 0 || opts.Margin > maxMargin {
		return 0, 0, 0, validationErr("margin", "err.barcode.invalid_dimensions", "margin must be between 0 and 256")
	}

	margin := opts.Margin
	if margin == 0 {
		margin = defaultMargin
	}

	w, h := opts.Width, opts.Height
	if f.is2D() {
		if w == 0 && h == 0 {
			w, h = default2DSize, default2DSize
		} else if w == 0 {
			w = h
		} else if h == 0 {
			h = w
		}
		return w, h, margin, nil
	}

	if w == 0 {
		w = default1DWidth
	}
	if h == 0 {
		h = default1DHeight
	}
	return w, h, margin, nil
}

func validateContent(f Format, content string) error {
	if content == "" || len(content) > maxContentLen {
		return validationErr("content", "err.barcode.invalid_content", "content must be 1..4096 characters")
	}

	switch f {
	case FormatEAN13:
		if (len(content) != 12 && len(content) != 13) || !isASCIIDigits(content) {
			return validationErr("content", "err.barcode.invalid_ean13", "ean13 content must be 12 or 13 ASCII digits")
		}
	case FormatEAN8:
		if (len(content) != 7 && len(content) != 8) || !isASCIIDigits(content) {
			return validationErr("content", "err.barcode.invalid_ean8", "ean8 content must be 7 or 8 ASCII digits")
		}
	case FormatCode39:
		for i := range len(content) {
			if !isCode39Char(content[i]) {
				return validationErr("content", "err.barcode.invalid_code39", "code39 content contains unsupported characters")
			}
		}
	case FormatCode128:
		for i := range len(content) {
			if content[i] < 0x20 || content[i] > 0x7e {
				return validationErr("content", "err.barcode.invalid_code128", "code128 content must be printable ASCII")
			}
		}
	}
	return nil
}

func encode(f Format, content string) (barcode.Barcode, error) {
	switch f {
	case FormatCode128:
		return code128.Encode(content)
	case FormatEAN13:
		return ean.Encode(content)
	case FormatEAN8:
		return ean.Encode(content)
	case FormatCode39:
		return code39.Encode(content, false, false)
	case FormatQR:
		return qr.Encode(content, qr.M, qr.Auto)
	case FormatDataMatrix:
		return datamatrix.Encode(content)
	default:
		return nil, fmt.Errorf("unsupported format %q", f)
	}
}

func writeSVGRect(buf *bytes.Buffer, x, y, w, h float64) {
	buf.WriteString(`<rect x="`)
	buf.WriteString(formatCoord(x))
	buf.WriteString(`" y="`)
	buf.WriteString(formatCoord(y))
	buf.WriteString(`" width="`)
	buf.WriteString(formatCoord(w))
	buf.WriteString(`" height="`)
	buf.WriteString(formatCoord(h))
	buf.WriteString(`"/>`)
}

func formatCoord(v float64) string {
	s := strconv.FormatFloat(v, 'f', 2, 64)
	s = strings.TrimRight(s, "0")
	return strings.TrimRight(s, ".")
}

func isDark(c color.Color) bool {
	if c == nil {
		return false
	}
	r, g, b, a := c.RGBA()
	if a == 0 {
		return false
	}
	return (r+g+b)/3 < 0x8000
}

func isASCIIDigits(s string) bool {
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func isCode39Char(c byte) bool {
	if (c >= '0' && c <= '9') || (c >= 'A' && c <= 'Z') {
		return true
	}
	switch c {
	case '-', '.', ' ', '$', '/', '+', '%':
		return true
	default:
		return false
	}
}

func validationErr(field, i18nKey, msg string) error {
	return errcontract.ValidationFailed(i18nKey, &errv1.FieldErrorInfo{
		Field:   field,
		Code:    "VALIDATION_FAILED",
		I18NKey: i18nKey,
		Message: msg,
	})
}
