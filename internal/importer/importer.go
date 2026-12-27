// Package importer validates staged ERP workbooks and can commit an approved
// batch to a private SQLite database.
package importer

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite" // Register the pure-Go SQLite driver with database/sql.
)

const (
	baselineBatch = 0
	incomingBatch = 1
	maxIssues     = 25
)

const (
	// QuantityScale is the database's decimal scale for shipped quantities.
	QuantityScale = 3
	// PriceScale is the database's decimal scale for USD unit prices.
	PriceScale = 6
	// AmountScale is the database's decimal scale for extensions and invoice totals.
	AmountScale = 2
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
	Target        Target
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

// Report summarizes validation and the operator's proposed coverage decision.
// A nil Comparison means validation blocked comparison.
type Report struct {
	Sheets           []Sheet        `json:"sheets"`
	ErrorCount       int            `json:"error_count"`
	ErrorKinds       map[string]int `json:"error_kinds,omitempty"`
	Issues           []Issue        `json:"issues,omitempty"`
	Comparison       *Comparison    `json:"comparison,omitempty"`
	History          *History       `json:"history,omitempty"`
	Linkage          *Linkage       `json:"linkage,omitempty"`
	Committed        bool           `json:"committed,omitempty"`
	CompleteThrough  string         `json:"complete_through,omitempty"`
	NoCoverageChange bool           `json:"no_coverage_change,omitempty"`
}

// History summarizes validated incoming identifiers and basic ship-to ZIP coverage.
type History struct {
	CustomersAcrossDivisions int `json:"customer_numbers_across_divisions"`
	USZipCandidates          int `json:"us_zip_candidates"`
	USWithoutUsableZIP       int `json:"us_without_zip_candidate"`
	NonUSShipTo              int `json:"non_us_ship_to"`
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
	if r.ErrorKinds == nil {
		r.ErrorKinds = make(map[string]int)
	}
	r.ErrorKinds[message]++
	if len(r.Issues) < maxIssues {
		r.Issues = append(r.Issues, Issue{sheet.File, sheet.Name, row, message})
	}
}

// Run validates workbooks in private staging and previews against a workbook or
// database baseline. A database write requires approval of the validated report.
// It returns input problems in Report and operational errors separately.
func Run(ctx context.Context, paths []string, options Options) (report Report, err error) {
	started := time.Now()
	if len(paths) == 0 {
		return report, errors.New("at least one incoming workbook is required")
	}
	if err := options.validate(started); err != nil {
		return report, err
	}
	report.CompleteThrough = options.Target.CompleteThrough
	report.NoCoverageChange = options.Target.NoCoverageChange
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
	if report.ErrorCount != 0 {
		return report, nil
	}
	report.History, err = auditHistory(ctx, db)
	if err != nil {
		return report, err
	}
	if options.Target.Path != "" {
		err = loadTarget(ctx, options.Target, dbPath, &report, started)
	} else {
		report.Comparison, err = compare(ctx, dbPath)
		if err == nil && !report.Blocked() {
			report.Linkage, err = previewLinkage(ctx, db, workbookDocuments)
		}
	}
	return report, err
}

// validate checks the coverage choice, database, scales, and mapping before opening any files.
func (o Options) validate(today time.Time) error {
	through := o.Target.CompleteThrough
	if (through != "" && o.Target.NoCoverageChange) || (o.Target.Confirm != nil && through == "" && !o.Target.NoCoverageChange) {
		return errors.New("choose exactly one of -complete-through YYYY-MM-DD or -no-coverage-change when committing (previews may omit both)")
	}
	if through != "" {
		date, err := time.Parse(time.DateOnly, through)
		if err != nil || date.IsZero() || date.Year() < 1 || date.Format(time.DateOnly) != through || through > today.Format(time.DateOnly) {
			return errors.New("-complete-through must be a valid YYYY-MM-DD date no later than today")
		}
	}
	if o.Target.Path == "" && o.Target.Confirm != nil {
		return errors.New("commit requires a migrated private database")
	}
	if o.Target.Path != "" {
		if len(o.Baseline) != 0 || o.QuantityScale != QuantityScale || o.PriceScale != PriceScale || o.AmountScale != AmountScale {
			return fmt.Errorf("database comparison requires schema scales %d/%d/%d and no workbook baseline",
				QuantityScale, PriceScale, AmountScale)
		}
		info, err := os.Stat(o.Target.Path)
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
			return errors.New("database must exist and be a private file (owner access only)")
		}
	}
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
