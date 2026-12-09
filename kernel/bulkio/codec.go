// Package bulkio implements #16 asynchronous CSV/XLSX bulk import/export jobs
// powered by River jobs, TxManager row batching, StorageDriver persistence,
// CSV formula-injection neutralization, and structured per-row error reporting.
package bulkio

import (
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/xuri/excelize/v2"
)

const (
	// Supported file formats for BulkIO jobs.
	FormatCSV  = "csv"
	FormatXLSX = "xlsx"
	FormatJSON = "json"
)

// SanitizeCSVCell prefixes potentially dangerous spreadsheet formula lead
// characters ('=', '+', '-', '@', '\t', '\r') with a single quote to mitigate
// CSV formula injection when opened in desktop spreadsheet applications.
func SanitizeCSVCell(val string) string {
	if val == "" {
		return val
	}
	switch val[0] {
	case '=', '+', '-', '@', '\t', '\r':
		return "'" + val
	default:
		return val
	}
}

const (
	maxBulkFileBytes = 10 << 20 // 10 MiB
	maxBulkRows      = 50000
)

// ReadCSV parses a UTF-8 CSV stream into header names and 1-based data row maps.
func ReadCSV(r io.Reader) ([]string, []map[string]string, error) {
	if r == nil {
		return nil, nil, errors.New("bulkio: csv reader is nil")
	}
	raw, err := io.ReadAll(io.LimitReader(r, maxBulkFileBytes+1))
	if err != nil {
		return nil, nil, fmt.Errorf("bulkio: read csv: %w", err)
	}
	if len(raw) > maxBulkFileBytes {
		return nil, nil, fmt.Errorf("bulkio: csv exceeds maximum size of %d bytes", maxBulkFileBytes)
	}
	// Strip UTF-8 BOM if exported by Excel/Windows tools.
	raw = bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})

	cr := csv.NewReader(bytes.NewReader(raw))
	records, err := cr.ReadAll()
	if err != nil {
		return nil, nil, fmt.Errorf("bulkio: parse csv: %w", err)
	}
	if len(records)-1 > maxBulkRows {
		return nil, nil, fmt.Errorf("bulkio: csv exceeds maximum row count of %d", maxBulkRows)
	}
	return recordsToMaps(records)
}

// WriteCSV encodes headers and rows as UTF-8 CSV while applying SanitizeCSVCell
// to every header and cell value to prevent spreadsheet formula injection.
func WriteCSV(w io.Writer, headers []string, rows []map[string]string) error {
	if w == nil {
		return errors.New("bulkio: csv writer is nil")
	}
	cw := csv.NewWriter(w)

	sanitizedHeaders := make([]string, len(headers))
	for i, h := range headers {
		sanitizedHeaders[i] = SanitizeCSVCell(h)
	}
	if err := cw.Write(sanitizedHeaders); err != nil {
		return fmt.Errorf("bulkio: write csv headers: %w", err)
	}

	record := make([]string, len(headers))
	for _, row := range rows {
		for i, h := range headers {
			record[i] = SanitizeCSVCell(row[h])
		}
		if err := cw.Write(record); err != nil {
			return fmt.Errorf("bulkio: write csv row: %w", err)
		}
	}

	cw.Flush()
	if err := cw.Error(); err != nil {
		return fmt.Errorf("bulkio: flush csv: %w", err)
	}
	return nil
}

// ReadXLSX parses the first worksheet of an XLSX stream into header names and row maps.
func ReadXLSX(r io.Reader) ([]string, []map[string]string, error) {
	if r == nil {
		return nil, nil, errors.New("bulkio: xlsx reader is nil")
	}
	raw, err := io.ReadAll(io.LimitReader(r, maxBulkFileBytes+1))
	if err != nil {
		return nil, nil, fmt.Errorf("bulkio: read xlsx: %w", err)
	}
	if len(raw) > maxBulkFileBytes {
		return nil, nil, fmt.Errorf("bulkio: xlsx exceeds maximum size of %d bytes", maxBulkFileBytes)
	}
	f, err := excelize.OpenReader(bytes.NewReader(raw))
	if err != nil {
		return nil, nil, fmt.Errorf("bulkio: open xlsx: %w", err)
	}
	defer func() { _ = f.Close() }()

	sheets := f.GetSheetList()
	if len(sheets) == 0 {
		return nil, nil, errors.New("bulkio: xlsx workbook contains no worksheets")
	}
	records, err := f.GetRows(sheets[0])
	if err != nil {
		return nil, nil, fmt.Errorf("bulkio: read xlsx sheet %q: %w", sheets[0], err)
	}
	if len(records)-1 > maxBulkRows {
		return nil, nil, fmt.Errorf("bulkio: xlsx exceeds maximum row count of %d", maxBulkRows)
	}
	return recordsToMaps(records)
}

// WriteXLSX encodes headers and rows into an XLSX workbook written to w using
// explicit string cells so spreadsheet formulas are never evaluated automatically.
func WriteXLSX(w io.Writer, sheetName string, headers []string, rows []map[string]string) error {
	if w == nil {
		return errors.New("bulkio: xlsx writer is nil")
	}
	sheet := strings.TrimSpace(sheetName)
	if sheet == "" {
		sheet = "Export"
	}

	f := excelize.NewFile()
	defer func() { _ = f.Close() }()

	defaultSheet := f.GetSheetName(0)
	if defaultSheet != sheet {
		if err := f.SetSheetName(defaultSheet, sheet); err != nil {
			return fmt.Errorf("bulkio: rename xlsx sheet: %w", err)
		}
	}

	for colIdx, h := range headers {
		cell, err := excelize.CoordinatesToCellName(colIdx+1, 1)
		if err != nil {
			return err
		}
		if err := f.SetCellStr(sheet, cell, SanitizeCSVCell(h)); err != nil {
			return err
		}
	}

	for rowIdx, row := range rows {
		for colIdx, h := range headers {
			cell, err := excelize.CoordinatesToCellName(colIdx+1, rowIdx+2)
			if err != nil {
				return err
			}
			if err := f.SetCellStr(sheet, cell, SanitizeCSVCell(row[h])); err != nil {
				return err
			}
		}
	}

	if err := f.Write(w); err != nil {
		return fmt.Errorf("bulkio: write xlsx: %w", err)
	}
	return nil
}

func recordsToMaps(records [][]string) ([]string, []map[string]string, error) {
	if len(records) == 0 {
		return nil, nil, errors.New("bulkio: input contains no header row")
	}

	rawHeaders := records[0]
	headers := make([]string, len(rawHeaders))
	for i, h := range rawHeaders {
		clean := strings.TrimSpace(h)
		if clean == "" {
			return nil, nil, fmt.Errorf("bulkio: empty column header at index %d", i)
		}
		headers[i] = clean
	}

	rows := make([]map[string]string, 0, max(0, len(records)-1))
	for _, rec := range records[1:] {
		row := make(map[string]string, len(headers))
		allEmpty := true
		for i, h := range headers {
			var val string
			if i < len(rec) {
				val = strings.TrimSpace(rec[i])
			}
			if val != "" {
				allEmpty = false
			}
			row[h] = val
		}
		if !allEmpty {
			rows = append(rows, row)
		}
	}

	return headers, rows, nil
}
