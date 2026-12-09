package report

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"

	"github.com/Setiawan-22/yggdrasil/kernel/barcode"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
)

// BinaryRunner compiles a sanitized Typst source document into PDF bytes.
type BinaryRunner func(ctx context.Context, typstSource string) ([]byte, error)

// TypstDriver implements ReportDriver for PDF generation using Typst.
type TypstDriver struct {
	runner BinaryRunner
}

// NewTypstDriver constructs a TypstDriver. When runner is nil, the system `typst` CLI is used.
func NewTypstDriver(runner BinaryRunner) *TypstDriver {
	if runner == nil {
		runner = defaultTypstRunner
	}
	return &TypstDriver{runner: runner}
}

// Name implements ReportDriver.
func (d *TypstDriver) Name() string { return "typst" }

// Format implements ReportDriver.
func (d *TypstDriver) Format() string { return FormatPDF }

// Render compiles in.Definition + in.Data + in.Rows into Typst markup and renders PDF bytes.
func (d *TypstDriver) Render(ctx context.Context, in RenderInput) ([]byte, string, error) {
	if d == nil || d.runner == nil {
		return nil, "", errcontract.ServiceUnavailable("err.report.typst_unavailable")
	}
	src, err := CompileToTypstSource(in)
	if err != nil {
		return nil, "", err
	}
	pdf, err := d.runner(ctx, src)
	if err != nil {
		return nil, "", err
	}
	return pdf, "application/pdf", nil
}

// CompileToTypstSource builds a sanitized Typst (.typ) document from a ReportDefinition and data.
func CompileToTypstSource(in RenderInput) (string, error) {
	def := in.Definition
	var b strings.Builder

	fmt.Fprintf(&b, "#set page(width: %.2fmm, height: %.2fmm, margin: (top: %.2fmm, right: %.2fmm, bottom: %.2fmm, left: %.2fmm)",
		def.WidthMM, def.HeightMM,
		def.Margins.Top, def.Margins.Right, def.Margins.Bottom, def.Margins.Left,
	)

	if def.Header != nil && len(def.Header.Blocks) > 0 {
		hdr, err := renderBandContent(def.Header.Blocks, in)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&b, ", header: [%s]", hdr)
	}
	if def.Footer != nil && len(def.Footer.Blocks) > 0 {
		ftr, err := renderBandContent(def.Footer.Blocks, in)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&b, ", footer: [%s]", ftr)
	}
	b.WriteString(")\n")
	b.WriteString("#set text(size: 10pt)\n\n")

	for _, blk := range def.Blocks {
		rendered, err := renderBlock(blk, in)
		if err != nil {
			return "", err
		}
		b.WriteString(rendered)
		b.WriteString("\n")
	}
	return b.String(), nil
}

func renderBandContent(blocks []Block, in RenderInput) (string, error) {
	var b strings.Builder
	for _, blk := range blocks {
		part, err := renderBlock(blk, in)
		if err != nil {
			return "", err
		}
		b.WriteString(part)
		b.WriteByte(' ')
	}
	return b.String(), nil
}

func renderBlock(blk Block, in RenderInput) (string, error) {
	switch blk.Type {
	case BlockText:
		resolved := ResolveVariables(blk.Content, in.Data)
		escaped := EscapeTypstString(resolved)
		size := blk.FontSizePt
		if size <= 0 {
			size = 10
		}
		weight := "regular"
		if strings.EqualFold(blk.FontWeight, "bold") {
			weight = "bold"
		}
		align := normalizeAlign(blk.Align)
		return fmt.Sprintf(`#align(%s)[#text(size: %.1fpt, weight: "%s")[#("%s")]]`, align, size, weight, escaped), nil

	case BlockDivider:
		stroke := blk.StrokeWidthMM
		if stroke <= 0 {
			stroke = 0.3
		}
		return fmt.Sprintf(`#line(length: 100%%, stroke: %.2fmm)`, stroke), nil

	case BlockBarcode:
		resolved := ResolveVariables(blk.Content, in.Data)
		if strings.TrimSpace(resolved) == "" {
			return "", nil
		}
		bf := barcode.Format(strings.ToLower(strings.TrimSpace(blk.BarcodeFormat)))
		svgBytes, err := barcode.RenderSVG(bf, resolved, barcode.Options{})
		if err != nil {
			return "", err
		}
		wMM := blk.WidthMM
		if wMM <= 0 {
			wMM = 40
		}
		hMM := blk.HeightMM
		if hMM <= 0 {
			if bf == barcode.FormatQR || bf == barcode.FormatDataMatrix {
				hMM = wMM
			} else {
				hMM = 15
			}
		}
		escapedSVG := EscapeTypstString(string(svgBytes))
		return fmt.Sprintf(`#image.decode("%s", format: "svg", width: %.2fmm, height: %.2fmm)`, escapedSVG, wMM, hMM), nil

	case BlockTable:
		cols := extractTableColumns(ReportDefinition{Blocks: []Block{blk}}, in.Rows)
		if len(cols) == 0 {
			return "", nil
		}
		var sb strings.Builder
		colSpecs := make([]string, len(cols))
		for i, c := range cols {
			if c.WidthMM > 0 {
				colSpecs[i] = fmt.Sprintf("%.2fmm", c.WidthMM)
			} else {
				colSpecs[i] = "1fr"
			}
		}
		fmt.Fprintf(&sb, "#table(columns: (%s),\n", strings.Join(colSpecs, ", "))
		for _, c := range cols {
			label := c.Label
			if label == "" {
				label = c.Key
			}
			fmt.Fprintf(&sb, `  [*#("%s")*],`+"\n", EscapeTypstString(label))
		}
		for _, row := range in.Rows {
			for _, c := range cols {
				fmt.Fprintf(&sb, `  [#("%s")],`+"\n", EscapeTypstString(formatCell(row[c.Key])))
			}
		}
		sb.WriteString(")")
		return sb.String(), nil

	default:
		return "", nil
	}
}

func normalizeAlign(a string) string {
	switch strings.ToLower(strings.TrimSpace(a)) {
	case "center":
		return "center"
	case "right":
		return "right"
	default:
		return "left"
	}
}

func defaultTypstRunner(ctx context.Context, typstSource string) ([]byte, error) {
	bin, err := exec.LookPath("typst")
	if err != nil {
		return nil, errcontract.ServiceUnavailable("err.report.typst_unavailable").WithCause(err)
	}
	cmd := exec.CommandContext(ctx, bin, "compile", "-", "-", "--format", "pdf")
	cmd.Stdin = strings.NewReader(typstSource)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, errcontract.Internal(fmt.Errorf("report: typst compile failed: %w: %s", err, strings.TrimSpace(stderr.String())))
	}
	return stdout.Bytes(), nil
}
