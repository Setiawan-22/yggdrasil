package report

import (
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/xuri/excelize/v2"
)

const (
	FormatPDF  = "pdf"
	FormatXLSX = "xlsx"
	FormatCSV  = "csv"
)

// RenderInput carries the validated report definition, merged data, and tabular rows
// passed to a ReportDriver.
type RenderInput struct {
	Definition ReportDefinition
	Data       map[string]any
	Rows       []map[string]any
	Params     map[string]any
	ReportKey  string
	Title      string
	TraceID    string
}

// ReportDriver is the official driver interface for rendering a ReportDefinition
// into a target output format (e.g. Typst PDF, XLSX, CSV).
type ReportDriver interface {
	Name() string
	Format() string
	Render(ctx context.Context, in RenderInput) (content []byte, contentType string, err error)
}

// DriverRegistry maps normalized output format names ("pdf", "xlsx", "csv") to ReportDriver implementations.
type DriverRegistry struct {
	mu      sync.RWMutex
	drivers map[string]ReportDriver
}

// NewDriverRegistry constructs a DriverRegistry pre-populated with drivers.
func NewDriverRegistry(drivers ...ReportDriver) *DriverRegistry {
	reg := &DriverRegistry{
		drivers: make(map[string]ReportDriver, len(drivers)),
	}
	for _, d := range drivers {
		if d != nil {
			_ = reg.Register(d)
		}
	}
	return reg
}

// Register adds or replaces a ReportDriver for its declared Format().
func (r *DriverRegistry) Register(d ReportDriver) error {
	if r == nil || d == nil {
		return errors.New("report: driver is required")
	}
	format := strings.ToLower(strings.TrimSpace(d.Format()))
	if format == "" {
		return errors.New("report: driver format is required")
	}
	r.mu.Lock()
	r.drivers[format] = d
	r.mu.Unlock()
	return nil
}

// Get returns the registered ReportDriver for format.
func (r *DriverRegistry) Get(format string) (ReportDriver, bool) {
	if r == nil {
		return nil, false
	}
	r.mu.RLock()
	d, ok := r.drivers[strings.ToLower(strings.TrimSpace(format))]
	r.mu.RUnlock()
	return d, ok
}

// CSVDriver renders tabular report data as RFC 4180 CSV with formula-injection protection.
type CSVDriver struct{}

// Name implements ReportDriver.
func (CSVDriver) Name() string { return "csv" }

// Format implements ReportDriver.
func (CSVDriver) Format() string { return FormatCSV }

// Render exports the report's table columns and rows as CSV.
func (CSVDriver) Render(_ context.Context, in RenderInput) ([]byte, string, error) {
	cols := extractTableColumns(in.Definition, in.Rows)

	var buf bytes.Buffer
	w := csv.NewWriter(&buf)

	if len(cols) > 0 {
		headers := make([]string, len(cols))
		for i, c := range cols {
			label := c.Label
			if label == "" {
				label = c.Key
			}
			headers[i] = neutralizeCSVFormula(label)
		}
		if err := w.Write(headers); err != nil {
			return nil, "", fmt.Errorf("report: write csv headers: %w", err)
		}
		for _, row := range in.Rows {
			rec := make([]string, len(cols))
			for i, c := range cols {
				rec[i] = neutralizeCSVFormula(formatCell(row[c.Key]))
			}
			if err := w.Write(rec); err != nil {
				return nil, "", fmt.Errorf("report: write csv row: %w", err)
			}
		}
	}
	w.Flush()
	if err := w.Error(); err != nil {
		return nil, "", fmt.Errorf("report: flush csv: %w", err)
	}
	return buf.Bytes(), "text/csv; charset=utf-8", nil
}

// XLSXDriver renders tabular report data as an Excel (.xlsx) workbook using excelize.
type XLSXDriver struct{}

// Name implements ReportDriver.
func (XLSXDriver) Name() string { return "xlsx" }

// Format implements ReportDriver.
func (XLSXDriver) Format() string { return FormatXLSX }

// Render exports the report's table columns and rows as an XLSX spreadsheet.
func (XLSXDriver) Render(_ context.Context, in RenderInput) ([]byte, string, error) {
	f := excelize.NewFile()
	defer func() { _ = f.Close() }()

	const sheet = "Report"
	defaultSheet := f.GetSheetName(0)
	if defaultSheet != sheet {
		_ = f.SetSheetName(defaultSheet, sheet)
	}

	cols := extractTableColumns(in.Definition, in.Rows)
	for i, c := range cols {
		cell, err := excelize.CoordinatesToCellName(i+1, 1)
		if err != nil {
			return nil, "", fmt.Errorf("report: xlsx header cell: %w", err)
		}
		label := c.Label
		if label == "" {
			label = c.Key
		}
		if err := f.SetCellValue(sheet, cell, label); err != nil {
			return nil, "", fmt.Errorf("report: xlsx set header: %w", err)
		}
	}

	for rIdx, row := range in.Rows {
		for cIdx, c := range cols {
			cell, err := excelize.CoordinatesToCellName(cIdx+1, rIdx+2)
			if err != nil {
				return nil, "", fmt.Errorf("report: xlsx data cell: %w", err)
			}
			if err := f.SetCellValue(sheet, cell, sanitizeXLSXCell(row[c.Key])); err != nil {
				return nil, "", fmt.Errorf("report: xlsx set cell: %w", err)
			}
		}
	}

	buf, err := f.WriteToBuffer()
	if err != nil {
		return nil, "", fmt.Errorf("report: write xlsx buffer: %w", err)
	}
	return buf.Bytes(), "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", nil
}

func extractTableColumns(def ReportDefinition, rows []map[string]any) []TableColumn {
	for _, b := range def.Blocks {
		if b.Type == BlockTable && len(b.Columns) > 0 {
			return b.Columns
		}
	}
	if len(rows) == 0 {
		return nil
	}
	keys := make([]string, 0, len(rows[0]))
	for k := range rows[0] {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	cols := make([]TableColumn, len(keys))
	for i, k := range keys {
		cols[i] = TableColumn{Key: k, Label: k}
	}
	return cols
}

func formatCell(v any) string {
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}

func sanitizeXLSXCell(v any) any {
	if s, ok := v.(string); ok {
		return neutralizeCSVFormula(s)
	}
	return v
}

func neutralizeCSVFormula(s string) string {
	if s == "" {
		return s
	}
	switch s[0] {
	case '=', '+', '-', '@', '\t', '\r':
		return "'" + s
	default:
		return s
	}
}
