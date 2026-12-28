package importer

import (
	"database/sql"
	"testing"

	"github.com/Fepozopo/bsc-sales/internal/salesdb"
)

// revisedLine adds a sales order, the specified source, and an apply-to reference
// to a fictional typed invoice line.
func revisedLine(number, amount, typ, source, applyTo string) []any {
	row := fixtureLine(number, "SKU", amount, typ)
	row[3] = source
	return append(row, "SalesOrderNo", "00017", "ApplyToInvoiceNo", applyTo)
}

// TestRevisedImport exercises type classification, normalization, and the
// persisted authorization data for linked pairs through the workbook entry point.
func TestRevisedImport(t *testing.T) {
	path, db := privateDatabase(t)
	invoice := revisedLine("00001", "50", "IN", "BSC", "")
	invoice[7] = "2022-01-01"
	blankBill := revisedLine("00001", "50", "IN", "BSC", "")
	blankBill[7] = invoice[7]
	for col := 13; col <= 27; col += 2 {
		blankBill[col] = ""
	}
	credit := revisedLine("00001", "-100", "CM", "21", "00001")
	another := revisedLine("00003", "0", "CM", "OAT", "00001")
	negativeInvoice := revisedLine("00004", "-7", "IN", "OAT", "")
	adjustment := revisedLine("00005", "-3", "AD", "OAT", "00001")
	wrongAccount := revisedLine("00006", "-5", "CM", "GTG", "00001")
	wrongAccount[9] = "00099"
	debitMemo := revisedLine("00007", "12", "DM", "OAT", "00001")
	adjustment[7], debitMemo[7] = "2024-01-01", "2024-02-01"
	unmapped := revisedLine("00008", "4", "XX", "OAT", "")

	first := workbook(t, "revised.xlsx", [][]any{blankBill, credit, invoice, another, negativeInvoice, adjustment, wrongAccount, debitMemo, unmapped})
	second := workbook(t, "reordered.xlsx", [][]any{invoice, credit, blankBill, another, negativeInvoice, adjustment, wrongAccount, debitMemo, unmapped})
	o := testOptions(t)
	report, err := Run(t.Context(), []string{first}, o)
	wantLinkage := Linkage{LinkedCredits: 2, CrossSourcePairs: 2, ReviewLinks: 1, DebitMemos: 1, Adjustments: 1, UnmappedTypes: 1}
	if err != nil || report.Blocked() || report.Linkage == nil || *report.Linkage != wantLinkage ||
		report.Comparison.Purchases != 2 || report.Comparison.Credits != 3 {
		t.Fatalf("workbook preview = %+v, %v; want linkage %+v, two invoices and three credit memos", report, err, wantLinkage)
	}
	o.Target = Target{Path: path, Confirm: func(Report) bool { return true }, NoCoverageChange: true}
	report, err = Run(t.Context(), []string{first}, o)
	if err != nil || !report.Committed || report.Linkage == nil || *report.Linkage != wantLinkage {
		t.Fatalf("commit = %+v, %v; want linkage %+v", report, err, wantLinkage)
	}
	if got := rowCount(t, db, `
		SELECT count(*) FROM orders
		WHERE (invoice_no = '00001' AND erp_invoice_type = 'IN' AND invoice_total = 10000
		       AND bill_to_name = 'Example Books' AND bill_to_country = 'US' AND sales_order_no = '00017')
		   OR (invoice_no = '00001' AND erp_invoice_type = 'CM' AND invoice_total = -10000
		       AND sales_source = '21' AND effective_sales_source = '21' AND apply_to_invoice_no = '00001')
		   OR (invoice_no = '00003' AND invoice_total = 0 AND document_type = 'credit')
		   OR (invoice_no = '00004' AND invoice_total = -700 AND document_type = 'purchase')
	`); got != 4 {
		t.Fatalf("stored %d/4 expected typed, signed document headers", got)
	}
	if got := rowCount(t, db, "SELECT count(*) FROM order_lines"); got != 9 {
		t.Fatalf("stored %d lines; want all nine", got)
	}
	for _, test := range []struct {
		name    string
		sources string
		count   int
		net     int
	}{
		{"credit source sees its pair", `["21"]`, 2, 0},
		{"invoice source sees both direct links", `["BSC"]`, 3, 0},
		{"combined access does not double count", `["21","BSC"]`, 3, 0},
		{"debit and adjustment affect net without inheriting 21 access", `["OAT"]`, 5, 10200},
		{"wrong account never gains access", `["GTG"]`, 0, 0},
		{"blank permission does not bypass review", `[""]`, 0, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			assertVisibleTotals(t, db, test.sources, test.count, test.net)
		})
	}
	customers, err := salesdb.New(db).ListInactiveCustomers(t.Context(), salesdb.ListInactiveCustomersParams{
		Cutoff: "2023-01-01", SalesSources: `["BSC","OAT"]`, PageSize: 50,
	})
	if err != nil || len(customers) != 1 || customers[0].PurchaseInvoiceNo != "00001" ||
		customers[0].PurchaseInvoiceDate != "2022-01-01" {
		t.Fatalf("inactive customers = %+v, %v; want last purchase on 2022-01-01 despite newer debit memo and adjustment", customers, err)
	}
	report, err = Run(t.Context(), []string{second}, o)
	if err != nil || !report.Committed || report.Comparison.Unchanged != 8 || report.Comparison.New != 0 {
		t.Fatalf("reordered repeat = %+v, %v; want eight unchanged documents", report, err)
	}
}

// TestLinkageRechecksEarlierCredits proves that a pre-invoice blank credit moves
// out of Blank scope when a later workbook supplies its exact apply-to invoice.
func TestLinkageRechecksEarlierCredits(t *testing.T) {
	path, db := privateDatabase(t)
	o := testOptions(t)
	o.Target = Target{Path: path, Confirm: func(Report) bool { return true }, NoCoverageChange: true}
	credit := revisedLine("00012", "-50", "CM", "", "00011")
	unapplied := revisedLine("00013", "-10", "CM", "", "")
	earlier := workbook(t, "earlier.xlsx", [][]any{credit, unapplied})
	report, err := Run(t.Context(), []string{earlier}, o)
	if err != nil || !report.Committed || report.Linkage == nil || report.Linkage.BlankCredits != 2 {
		t.Fatalf("pre-invoice credits = %+v, %v; want two credits visible under Blank", report, err)
	}
	assertVisibleTotals(t, db, `[""]`, 2, -6000)
	assertVisibleTotals(t, db, `["OAT"]`, 0, 0)

	invoice := revisedLine("00011", "75", "IN", "OAT", "")
	invoice[7] = "2022-01-01"
	later := workbook(t, "later.xlsx", [][]any{invoice})
	report, err = Run(t.Context(), []string{later}, o)
	if err != nil || !report.Committed || report.Linkage == nil || report.Linkage.EarlierCreditsLinked != 1 {
		t.Fatalf("later invoice = %+v, %v; want commit and resolution of earlier credit", report, err)
	}
	assertVisibleTotals(t, db, `[""]`, 1, -1000)
	assertVisibleTotals(t, db, `["OAT"]`, 2, 2500)
	if got := rowCount(t, db, `
		SELECT count(*) FROM order_credit_links l
		JOIN orders c ON c.order_id = l.credit_order_id
		JOIN orders i ON i.order_id = l.invoice_order_id
		WHERE c.invoice_no = '00012' AND i.invoice_no = '00011'
		  AND c.sales_source = '' AND c.effective_sales_source = 'OAT'
	`); got != 1 {
		t.Fatalf("found %d persisted links with the original and inherited sources; want one", got)
	}
}

// TestRevisedImportRejectsCompetingHeaders guards against merging two populated
// bill-to snapshots or two customer accounts under the same typed document key.
func TestRevisedImportRejectsCompetingHeaders(t *testing.T) {
	for _, test := range []struct {
		name, diagnostic string
		valueColumn      int
	}{
		{"bill-to", "invoice fields disagree: bill-to details", 15},
		{"customer", "invoice fields disagree: CustomerNo", 9},
	} {
		t.Run(test.name, func(t *testing.T) {
			one := revisedLine("00001", "50", "IN", "BSC", "")
			two := revisedLine("00001", "50", "IN", "BSC", "")
			two[test.valueColumn] = "different"
			input := workbook(t, "conflict.xlsx", [][]any{one, two})
			report, err := Run(t.Context(), []string{input}, testOptions(t))
			if err != nil || !report.Blocked() || report.ErrorKinds[test.diagnostic] != 1 {
				t.Fatalf("conflicting headers = %+v, %v; want %q", report, err, test.diagnostic)
			}
		})
	}
}

// TestImportRequiresInvoiceType checks that untyped rows block the batch before
// confirmation or comparison and never reach the reporting database.
func TestImportRequiresInvoiceType(t *testing.T) {
	untyped := fixtureLine("00001", "SKU", "50", "")
	path, db := privateDatabase(t)
	for _, test := range []struct {
		name, diagnostic string
		row              []any
	}{
		{"missing field", "required label InvoiceType is missing", untyped[:len(untyped)-2]},
		{"empty value", "InvoiceType is empty", untyped},
		{"whitespace value", "InvoiceType is empty", fixtureLine("00001", "SKU", "50", "  ")},
	} {
		t.Run(test.name, func(t *testing.T) {
			input := workbook(t, "untyped.xlsx", [][]any{test.row})
			o := testOptions(t)
			o.Target = Target{Path: path, NoCoverageChange: true, Confirm: func(Report) bool {
				t.Error("untyped row reached confirmation")
				return true
			}}
			report, err := Run(t.Context(), []string{input}, o)
			if err != nil || !report.Blocked() || report.Comparison != nil || report.Committed ||
				report.ErrorKinds[test.diagnostic] != 1 {
				t.Fatalf("import = %+v, %v; want validation failure %q", report, err, test.diagnostic)
			}
		})
	}
	if count := rowCount(t, db, "SELECT COUNT(*) FROM orders"); count != 0 {
		t.Fatalf("stored %d untyped documents, want none", count)
	}
}

// assertVisibleTotals applies the stored source relation with EXISTS so an order
// that is visible through multiple sources contributes only once to totals.
func assertVisibleTotals(t *testing.T, db *sql.DB, sources string, wantCount, wantNet int) {
	t.Helper()
	var count, net int
	err := db.QueryRowContext(t.Context(), `
		SELECT count(*), COALESCE(sum(invoice_total), 0) FROM orders o
		WHERE EXISTS (
			SELECT 1 FROM order_sales_sources s
			WHERE s.order_id = o.order_id AND s.sales_source IN (SELECT value FROM json_each(?))
		)
	`, sources).Scan(&count, &net)
	if err != nil || count != wantCount || net != wantNet {
		t.Fatalf("sources %s: got (%d documents, %d cents), %v; want (%d, %d)",
			sources, count, net, err, wantCount, wantNet)
	}
}
