package report

import (
	"encoding/json"
	"fmt"
	"strings"

	errv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/err/v1"
	"github.com/Setiawan-22/yggdrasil/kernel/barcode"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
)

// PaperSize identifies supported page presets for report rendering.
type PaperSize string

const (
	PaperA4          PaperSize = "A4"
	PaperLetter      PaperSize = "Letter"
	PaperThermal80mm PaperSize = "Thermal80mm"
	PaperCustom      PaperSize = "Custom"
)

// Orientation identifies page orientation.
type Orientation string

const (
	OrientationPortrait  Orientation = "portrait"
	OrientationLandscape Orientation = "landscape"
)

// BlockType identifies supported WYSIWYG report blocks.
type BlockType string

const (
	BlockText    BlockType = "text"
	BlockTable   BlockType = "table"
	BlockBarcode BlockType = "barcode"
	BlockDivider BlockType = "divider"
)

// MarginsMM configures page margins in millimeters.
type MarginsMM struct {
	Top    float64 `json:"top"`
	Right  float64 `json:"right"`
	Bottom float64 `json:"bottom"`
	Left   float64 `json:"left"`
}

// SnapGuide represents a designer ruler guide line in millimeters.
type SnapGuide struct {
	Axis  string  `json:"axis"` // "x" or "y"
	PosMM float64 `json:"pos_mm"`
}

// RulerConfig stores WYSIWYG designer ruler & snap-grid preferences.
type RulerConfig struct {
	ShowRuler  bool        `json:"show_ruler"`
	SnapToGrid bool        `json:"snap_to_grid"`
	GridMM     float64     `json:"grid_mm,omitempty"`
	Guides     []SnapGuide `json:"guides,omitempty"`
}

// TableColumn defines a column in a table block.
type TableColumn struct {
	Key     string  `json:"key"`
	Label   string  `json:"label"`
	WidthMM float64 `json:"width_mm,omitempty"`
	Align   string  `json:"align,omitempty"`
}

// Block defines a single layout element in a report band or body.
type Block struct {
	ID            string        `json:"id,omitempty"`
	Type          BlockType     `json:"type"`
	XMM           float64       `json:"x_mm,omitempty"`
	YMM           float64       `json:"y_mm,omitempty"`
	WidthMM       float64       `json:"width_mm,omitempty"`
	HeightMM      float64       `json:"height_mm,omitempty"`
	Content       string        `json:"content,omitempty"`
	FontSizePt    float64       `json:"font_size_pt,omitempty"`
	FontWeight    string        `json:"font_weight,omitempty"`
	Align         string        `json:"align,omitempty"`
	DataSource    string        `json:"data_source,omitempty"`
	Columns       []TableColumn `json:"columns,omitempty"`
	BarcodeFormat string        `json:"barcode_format,omitempty"`
	StrokeWidthMM float64       `json:"stroke_width_mm,omitempty"`
}

// Band defines a repeating header or footer section.
type Band struct {
	HeightMM float64 `json:"height_mm,omitempty"`
	Blocks   []Block `json:"blocks,omitempty"`
}

// ReportDefinition is the canonical WYSIWYG JSON schema stored in core.report_definitions.definition_json.
type ReportDefinition struct {
	PaperSize   PaperSize   `json:"paper_size"`
	Orientation Orientation `json:"orientation,omitempty"`
	WidthMM     float64     `json:"width_mm,omitempty"`
	HeightMM    float64     `json:"height_mm,omitempty"`
	Unit        string      `json:"unit,omitempty"`
	Margins     MarginsMM   `json:"margins"`
	Ruler       RulerConfig `json:"ruler,omitempty"`
	Header      *Band       `json:"header,omitempty"`
	Footer      *Band       `json:"footer,omitempty"`
	Blocks      []Block     `json:"blocks"`
}

// ParseAndValidateDefinition parses raw JSON into a ReportDefinition, normalizes defaults,
// and validates paper size, unit, margins, and blocks.
func ParseAndValidateDefinition(raw []byte) (ReportDefinition, error) {
	if len(raw) == 0 {
		return ReportDefinition{}, fieldValidationErr("definition_json", "REQUIRED", "err.validation.required", "definition_json is required")
	}
	var def ReportDefinition
	if err := json.Unmarshal(raw, &def); err != nil {
		return ReportDefinition{}, fieldValidationErr("definition_json", "INVALID_JSON", "err.report.invalid_definition", "invalid report definition JSON")
	}

	if def.Unit == "" {
		def.Unit = "mm"
	} else if def.Unit != "mm" {
		return ReportDefinition{}, fieldValidationErr("definition_json", "INVALID_UNIT", "err.report.invalid_definition", "unit must be mm")
	}

	if def.Orientation == "" {
		def.Orientation = OrientationPortrait
	} else if def.Orientation != OrientationPortrait && def.Orientation != OrientationLandscape {
		return ReportDefinition{}, fieldValidationErr("definition_json", "INVALID_ORIENTATION", "err.report.invalid_definition", "orientation must be portrait or landscape")
	}

	w, h, err := resolvePaperDimensions(def.PaperSize, def.Orientation, def.WidthMM, def.HeightMM)
	if err != nil {
		return ReportDefinition{}, err
	}
	def.WidthMM = w
	def.HeightMM = h

	if def.Margins.Top < 0 || def.Margins.Right < 0 || def.Margins.Bottom < 0 || def.Margins.Left < 0 {
		return ReportDefinition{}, fieldValidationErr("definition_json", "INVALID_MARGINS", "err.report.invalid_definition", "margins must be non-negative")
	}

	if err := validateBlocks(def.Blocks); err != nil {
		return ReportDefinition{}, err
	}
	if def.Header != nil {
		if err := validateBlocks(def.Header.Blocks); err != nil {
			return ReportDefinition{}, err
		}
	}
	if def.Footer != nil {
		if err := validateBlocks(def.Footer.Blocks); err != nil {
			return ReportDefinition{}, err
		}
	}

	return def, nil
}

func resolvePaperDimensions(size PaperSize, orient Orientation, customW, customH float64) (float64, float64, error) {
	var w, h float64
	switch size {
	case PaperA4:
		w, h = 210, 297
	case PaperLetter:
		w, h = 215.9, 279.4
	case PaperThermal80mm:
		w, h = 80, 200
	case PaperCustom:
		if customW <= 0 || customH <= 0 || customW > 2000 || customH > 2000 {
			return 0, 0, fieldValidationErr("definition_json", "INVALID_DIMENSIONS", "err.report.invalid_definition", "custom paper dimensions must be between 0 and 2000 mm")
		}
		w, h = customW, customH
	default:
		return 0, 0, fieldValidationErr("definition_json", "INVALID_PAPER_SIZE", "err.report.invalid_definition", "unsupported paper_size")
	}
	if orient == OrientationLandscape {
		return h, w, nil
	}
	return w, h, nil
}

func validateBlocks(blocks []Block) error {
	for i, b := range blocks {
		switch b.Type {
		case BlockText, BlockTable, BlockDivider:
		case BlockBarcode:
			if !barcode.Format(strings.ToLower(strings.TrimSpace(b.BarcodeFormat))).Valid() {
				return fieldValidationErr("definition_json", "INVALID_BARCODE_FORMAT", "err.report.invalid_definition", fmt.Sprintf("block[%d] has unsupported barcode_format", i))
			}
		default:
			return fieldValidationErr("definition_json", "INVALID_BLOCK_TYPE", "err.report.invalid_definition", fmt.Sprintf("block[%d] has unsupported type %q", i, b.Type))
		}
	}
	return nil
}

// ResolveVariables substitutes $variable and ${variable.nested} placeholders from data.
// Unknown variables resolve to the empty string so raw placeholders never leak into rendered documents.
func ResolveVariables(tmpl string, data map[string]any) string {
	if tmpl == "" || !strings.ContainsRune(tmpl, '$') {
		return tmpl
	}
	var out strings.Builder
	out.Grow(len(tmpl))

	for i := 0; i < len(tmpl); i++ {
		if tmpl[i] != '$' {
			out.WriteByte(tmpl[i])
			continue
		}
		if i+1 < len(tmpl) && tmpl[i+1] == '$' {
			out.WriteByte('$')
			i++
			continue
		}
		if i+1 < len(tmpl) && tmpl[i+1] == '{' {
			end := strings.IndexByte(tmpl[i+2:], '}')
			if end > 0 {
				path := tmpl[i+2 : i+2+end]
				out.WriteString(lookupVarPath(data, path))
				i = i + 2 + end
				continue
			}
		}
		start := i + 1
		end := start
		for end < len(tmpl) && isVarIdentChar(tmpl[end]) {
			end++
		}
		if end == start {
			out.WriteByte('$')
			continue
		}
		path := tmpl[start:end]
		out.WriteString(lookupVarPath(data, path))
		i = end - 1
	}
	return out.String()
}

func isVarIdentChar(c byte) bool {
	return (c >= 'a' && c <= 'z') ||
		(c >= 'A' && c <= 'Z') ||
		(c >= '0' && c <= '9') ||
		c == '_' || c == '.'
}

func lookupVarPath(data map[string]any, path string) string {
	if len(data) == 0 || path == "" {
		return ""
	}
	parts := strings.Split(path, ".")
	var cur any = data
	for _, p := range parts {
		m, ok := cur.(map[string]any)
		if !ok {
			return ""
		}
		val, exists := m[p]
		if !exists || val == nil {
			return ""
		}
		cur = val
	}
	return fmt.Sprint(cur)
}

// EscapeTypstString escapes untrusted text for safe inclusion inside a Typst quoted string literal ("..."),
// preventing Typst markup or #code injection.
func EscapeTypstString(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r == '\\':
			b.WriteString(`\\`)
		case r == '"':
			b.WriteString(`\"`)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\t':
			b.WriteString(`\t`)
		case r == '\r':
			continue
		case r < 0x20:
			continue
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func fieldValidationErr(field, code, i18nKey, msg string) error {
	return errcontract.ValidationFailed(i18nKey, &errv1.FieldErrorInfo{
		Field:   field,
		Code:    code,
		I18NKey: i18nKey,
		Message: msg,
	})
}
