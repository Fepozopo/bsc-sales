package importer

import (
	"archive/zip"
	"bytes"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xuri/excelize/v2"
)

// fixtureLine creates a typed invoice line with the given invoice, item and
// extension amount, using leading-zero identifiers for the other fields.
func fixtureLine(invoice, item, amount, typ string) []any {
	return []any{
		"ARDivisionNo", "01", "UDF_SALE_SOURCE", "BSC", "InvoiceNo", invoice, "InvoiceDate", 43831,
		"CustomerNo", "00042", "SalespersonNo", "007", "BillToName", "Example Books",
		"BillToAddress1", "50 Sample Way", "BillToAddress2", "", "BillToAddress3", "",
		"BillToCity", "Boston", "BillToState", "MA", "BillToZipCode", "02108", "BillToCountryCode", "USA",
		"ShipToName", "Example Receiving", "ShipToAddress1", "25 Demo Lane", "ShipToAddress2", "",
		"ShipToAddress3", "", "ShipToCity", "Boston", "ShipToState", "MA", "ShipToZipCode", "02109",
		"ShipToCountryCode", "USA", "ItemCode", item, "ItemCodeDesc", "Example item",
		"QuantityShipped", "-1.125", "UnitPrice", "2.375", "ExtensionAmt", amount,
		"InvoiceType", typ,
	}
}

// workbook saves each group of fictional rows as a separate worksheet using Excelize.
func workbook(t *testing.T, filename string, sheets ...[][]any) string {
	t.Helper()
	book := excelize.NewFile()
	t.Cleanup(func() { _ = book.Close() })
	for i, rows := range sheets {
		name := "Sheet1"
		if i != 0 {
			name, _ = excelize.ColumnNumberToName(i + 1)
			if _, err := book.NewSheet(name); err != nil {
				t.Fatal(err)
			}
		}
		for j, row := range rows {
			cell, err := excelize.CoordinatesToCellName(1, j+1)
			if err != nil {
				t.Fatal(err)
			}
			if err := book.SetSheetRow(name, cell, &row); err != nil {
				t.Fatal(err)
			}
		}
	}
	path := filepath.Join(t.TempDir(), filename)
	if err := book.SaveAs(path); err != nil {
		t.Fatal(err)
	}
	return path
}

// testOptions returns reviewed fixture scales and an isolated scratch directory.
func testOptions(t *testing.T) Options {
	t.Helper()
	return Options{TempDir: t.TempDir(), QuantityScale: QuantityScale, PriceScale: PriceScale, AmountScale: AmountScale}
}

// TestRunGroupsAndClassifies verifies cross-file and cross-sheet invoices, signed
// totals, blank scopes, zero-total purchases and distinct text identifiers.
func TestRunGroupsAndClassifies(t *testing.T) {
	first := fixtureLine("0001", "0005", "-2.50", "CM")
	second := fixtureLine("0001", "0006", "1.5", "CM")
	first[41], second[41] = "021091234", "021091234"
	zero := fixtureLine("1", "0006", "0", "IN")
	zero[3], zero[43] = "", ""
	a := workbook(t, "first.xlsx", [][]any{first}, [][]any{zero})
	b := workbook(t, "second.xlsx", [][]any{second})
	report, err := Run(t.Context(), []string{a, b}, testOptions(t))
	want := Comparison{New: 2, Purchases: 1, Credits: 1, ZeroTotal: 1, BlankSalesSource: 1, BlankShipToCountry: 1}
	if err != nil || report.Blocked() || report.Comparison == nil || *report.Comparison != want {
		t.Fatalf("Run() = %+v, %v; want comparison %+v", report, err, want)
	}
	if len(report.Sheets) != 3 || report.Sheets[0].ValueColumns["QuantityShipped"] != 50 {
		t.Fatalf("unexpected worksheet mappings: %+v", report.Sheets)
	}
	if report.History == nil || report.History.USZipCandidates != 1 {
		t.Fatalf("history = %+v; want one undashed US ZIP+4 candidate", report.History)
	}
}

// TestRunOverlap verifies typed matching, duplicate line multiplicity, and
// normalized comparisons without modifying baseline inputs.
func TestRunOverlap(t *testing.T) {
	a := fixtureLine("0001", "0005", "5", "IN")
	b := fixtureLine("0001", "0006", "-2.50", "IN")
	baseline := workbook(t, "baseline.xlsx", [][]any{a, b, a})
	original, err := os.ReadFile(baseline)
	if err != nil {
		t.Fatal(err)
	}
	normalized := fixtureLine("0001", "0005", "5.00", "IN")
	normalized[43] = "US"
	newZip := fixtureLine("0001", "0005", "5", "IN")
	newZip[41] = "2109"
	otherNewZip := fixtureLine("0001", "0006", "-2.50", "IN")
	otherNewZip[41] = "2109"
	for _, tc := range []struct {
		name        string
		rows        [][]any
		conflicting int
		newDocs     int
	}{
		{"reordered and normalized", [][]any{b, a, normalized}, 0, 0},
		{"missing repeated line", [][]any{b, a}, 1, 0},
		{"changed extension", [][]any{a, a, fixtureLine("0001", "0006", "-2.51", "IN")}, 1, 0},
		{"changed header", [][]any{newZip, otherNewZip, newZip}, 1, 0},
		{"same number, different type", [][]any{fixtureLine("0001", "0005", "-5", "CM")}, 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := workbook(t, "incoming.xlsx", tc.rows)
			o := testOptions(t)
			o.Baseline = []string{baseline}
			report, err := Run(t.Context(), []string{path}, o)
			if err != nil || report.Comparison == nil {
				t.Fatalf("Run() = %+v, %v; want a comparison", report, err)
			}
			if c := report.Comparison; c.Conflicting != tc.conflicting || c.New != tc.newDocs ||
				c.Unchanged != 1-tc.conflicting-tc.newDocs || report.Blocked() != (tc.conflicting != 0) {
				t.Fatalf("comparison = %+v; want %d conflict(s) and %d new invoice(s)", c, tc.conflicting, tc.newDocs)
			}
			entries, err := os.ReadDir(o.TempDir)
			if err != nil || len(entries) != 0 {
				t.Fatalf("scratch directory was not cleaned: %v, %v", entries, err)
			}
		})
	}
	after, err := os.ReadFile(baseline)
	if err != nil || !bytes.Equal(after, original) {
		t.Fatalf("baseline XLSX changed during the dry run: %v", err)
	}
}

// TestRunMapping verifies that unknown extra pairs do not require a hard-coded
// field count, but a renamed required field needs an explicit position override.
func TestRunMapping(t *testing.T) {
	row := fixtureLine("0001", "0005", "5", "IN")
	row[44] = "LegacyItem"
	row = append(row, "AnotherLabel", "")
	path := workbook(t, "changed-layout.xlsx", [][]any{row})
	o := testOptions(t)
	report, err := Run(t.Context(), []string{path}, o)
	if err != nil || !report.Blocked() || report.Comparison != nil {
		t.Fatalf("unmapped required field: Run() = %+v, %v", report, err)
	}
	o.ValueColumns = map[string]int{"ItemCode": 46}
	report, err = Run(t.Context(), []string{path}, o)
	if err != nil || report.Blocked() || report.Comparison == nil || report.Comparison.New != 1 ||
		report.Sheets[0].ValueColumns["ItemCode"] != 46 {
		t.Fatalf("reviewed mapping: Run() = %+v, %v; want 1 new invoice", report, err)
	}
}

// TestRunRejectsInvalidRows verifies fail-closed validation, location reporting
// and that invalid cell values never appear in diagnostics.
func TestRunRejectsInvalidRows(t *testing.T) {
	for _, tc := range []struct {
		name   string
		column int
		value  string
		want   string
	}{
		{"mixed sales sources", 3, "", "invoice fields disagree: UDF_SALE_SOURCE"},
		{"changed layout", 0, "ChangedLabel", "label differs"},
		{"bad date", 7, "hidden-test-value", "InvoiceDate"},
		{"bad decimal", 53, "hidden-test-value", "ExtensionAmt"},
		{"excess precision", 53, "0.001", "precision exceeds"},
		{"missing invoice", 5, "", "InvoiceNo is empty"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := fixtureLine("0001", "0005", "5", "IN")
			b := fixtureLine("0001", "0006", "-2.50", "IN")
			b[tc.column] = tc.value
			path := workbook(t, "invalid.xlsx", [][]any{a, b})
			report, err := Run(t.Context(), []string{path}, testOptions(t))
			if err != nil || !report.Blocked() || report.Comparison != nil || report.ErrorCount != 1 ||
				report.Issues[0].Row != 2 || !strings.Contains(report.Issues[0].Message, tc.want) ||
				strings.Contains(report.Issues[0].Message, "hidden-test-value") {
				t.Fatalf("Run() = %+v, %v; want one redacted block on row 2 (%s)", report, err, tc.want)
			}
		})
	}
}

// TestRunRejectsInvalidUTF8 guards against a worksheet decoder silently stopping
// after the last valid invoice instead of rejecting the entire workbook.
func TestRunRejectsInvalidUTF8(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bad-encoding.xlsx")
	var buf bytes.Buffer
	writer := zip.NewWriter(&buf)
	part, err := writer.Create("xl/worksheets/sheet1.xml")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write([]byte("<worksheet><sheetData></sheetData>\xff</worksheet>")); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	report, err := Run(t.Context(), []string{path}, testOptions(t))
	if err != nil || !report.Blocked() || report.Comparison != nil || report.ErrorCount != 1 ||
		!strings.Contains(report.Issues[0].Message, "UTF-8") {
		t.Fatalf("Run() = %+v, %v; want an invalid XML/UTF-8 issue", report, err)
	}
}

// TestCompareReadOnly verifies comparison leaves the staged SQLite file byte-for-byte intact.
func TestCompareReadOnly(t *testing.T) {
	path := workbook(t, "incoming.xlsx", [][]any{fixtureLine("0001", "0005", "5", "IN")})
	o := testOptions(t)
	dbPath := filepath.Join(o.TempDir, "staging.sqlite")
	ctx := t.Context()
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.ExecContext(ctx, stagingSchema); err != nil {
		t.Fatal(err)
	}
	var report Report
	if err := stage(ctx, db, o.TempDir, []string{path}, o, &report); err != nil || report.Blocked() {
		t.Fatalf("stage() = %v; report %+v", err, report)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	result, err := compare(ctx, dbPath)
	if err != nil || result.New != 1 {
		t.Fatalf("compare() = %+v, %v; want one new invoice", result, err)
	}
	after, err := os.ReadFile(dbPath)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("compare modified staged invoices: %v", err)
	}
}
