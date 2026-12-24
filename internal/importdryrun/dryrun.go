// Package importdryrun validates batches of ERP workbooks in disposable SQLite storage.
package importdryrun

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	_ "modernc.org/sqlite" // Register the pure-Go SQLite driver with database/sql.
)

const (
	baselineBatch = 0
	incomingBatch = 1
	maxIssues     = 25
)

// Options configures the comparison baseline, scratch location, numeric scales,
// and reviewed positions (one-based value columns, applied to incoming sheets).
type Options struct {
	Baseline      []string
	TempDir       string
	ValueColumns  map[string]int
	QuantityScale int
	PriceScale    int
	AmountScale   int
}

// Sheet describes the proposed mapping and number of data rows read from a worksheet.
type Sheet struct {
	File         string         `json:"file"`
	Name         string         `json:"sheet"`
	Baseline     bool           `json:"baseline,omitempty"`
	Rows         int            `json:"rows"`
	ValueColumns map[string]int `json:"value_columns,omitempty"`
}

// Issue records a validation problem without disclosing a cell value or invoice number.
type Issue struct {
	File    string `json:"file"`
	Sheet   string `json:"sheet,omitempty"`
	Row     int    `json:"row,omitempty"`
	Message string `json:"message"`
}

// Report summarizes the dry run. A nil Comparison means validation blocked comparison.
type Report struct {
	Sheets     []Sheet     `json:"sheets"`
	ErrorCount int         `json:"error_count"`
	Issues     []Issue     `json:"issues,omitempty"`
	Comparison *Comparison `json:"comparison,omitempty"`
}

// Comparison counts incoming invoices by overlap, document type, and missing source.
type Comparison struct {
	New                int `json:"new"`
	Unchanged          int `json:"unchanged"`
	Conflicting        int `json:"conflicting"`
	Credits            int `json:"credits"`
	Purchases          int `json:"purchases"`
	ZeroTotal          int `json:"zero_total"`
	BlankSalesSource   int `json:"blank_sales_source"`
	BlankShipToCountry int `json:"blank_ship_to_country"`
}

// Blocked reports whether validation or overlap conflicts prevent accepting the batch.
func (r Report) Blocked() bool {
	return r.ErrorCount != 0 || (r.Comparison != nil && r.Comparison.Conflicting != 0)
}

// addIssue records all error counts while bounding the diagnostic output.
func (r *Report) addIssue(sheet Sheet, row int, message string) {
	r.ErrorCount++
	if len(r.Issues) < maxIssues {
		r.Issues = append(r.Issues, Issue{sheet.File, sheet.Name, row, message})
	}
}

// Run validates workbooks and compares them with an optional XLSX baseline. Both
// batches are staged privately; the comparison is read-only and no application
// database is opened. It returns input problems in Report and operational errors separately.
func Run(ctx context.Context, paths []string, options Options) (report Report, err error) {
	if len(paths) == 0 {
		return report, errors.New("at least one incoming workbook is required")
	}
	if err := options.validate(); err != nil {
		return report, err
	}
	scratch, err := os.MkdirTemp(options.TempDir, "bsc-import-")
	if err != nil {
		return report, err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(scratch)) }()

	dbPath := filepath.Join(scratch, "staging.sqlite")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return report, err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(ctx, stagingSchema); err != nil {
		return report, fmt.Errorf("create staging database: %w", err)
	}

	if err := stage(ctx, db, scratch, paths, options, &report); err != nil {
		return report, err
	}
	if report.ErrorCount == 0 {
		report.Comparison, err = compare(ctx, dbPath)
	}
	return report, err
}

// validate rejects unsupported scales and mapping keys before opening any files.
func (o Options) validate() error {
	for _, scale := range []int{o.QuantityScale, o.PriceScale, o.AmountScale} {
		if scale < 0 || scale > 18 {
			return errors.New("numeric scales must be between 0 and 18")
		}
	}
	for field, col := range o.ValueColumns {
		if _, known := fieldIndexes[field]; !known {
			return errors.New("mapping override names an unsupported field")
		}
		if col < 2 || col%2 != 0 {
			return fmt.Errorf("%s override must name an even, one-based value column", field)
		}
	}
	return nil
}
