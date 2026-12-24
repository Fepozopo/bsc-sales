package importdryrun

import (
	"database/sql"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// TestImportMigrationBackfillsExistingOrders verifies a pre-import invoice's
// totals, existing document type, unit price, and foreign keys survive migration.
func TestImportMigrationBackfillsExistingOrders(t *testing.T) {
	path := filepath.Join(t.TempDir(), "previous.sqlite")
	migrate := func(args ...string) {
		t.Helper()
		base := []string{"-dir", "../../db/migrations", "-env=none", "sqlite3", path}
		cmd := exec.CommandContext(t.Context(), "goose", append(base, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("migrate %v: %v: %s", args, err, out)
		}
	}
	migrate("up-to", "2")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.ExecContext(t.Context(), `
		INSERT INTO salespeople VALUES ('007', 'Example Rep');
		INSERT INTO ship_to_addresses VALUES (1, 'Example St.', '', 'Boston', 'MA', '02108', 'US');
		INSERT INTO orders (
			order_id, invoice_no, invoice_date, customer_no, bill_to_name, salesperson_no,
			ship_to_address_id, ship_to_name, document_type
		) VALUES (1, '0001', '2020-01-01', '002', 'Example Books', '007', 1, 'Example Receiving', 'credit');
		INSERT INTO order_lines VALUES (1, 1, 'Item', 'Example item', -1000, 125, -125);
	`); err != nil {
		t.Fatal(err)
	}
	migrate("up")
	if got := rowCount(t, db, `
		SELECT COUNT(*) FROM orders o
		JOIN order_lines l ON l.order_id = o.order_id
		JOIN ship_to_addresses a ON a.address_id = o.ship_to_address_id
		WHERE o.invoice_no = '0001' AND o.invoice_total = -125 AND o.document_type = 'credit'
		  AND l.unit_price = 1250000 AND a.address3 = '' AND a.zip = '02108'
	`); got != 1 {
		t.Fatalf("migrated invoice was not preserved and backfilled; matched %d rows", got)
	}
	if got := rowCount(t, db, "SELECT COUNT(*) FROM pragma_foreign_key_check"); got != 0 {
		t.Fatalf("migration left %d dangling references", got)
	}
}

// privateDatabase migrates a test-only SQLite database using the application schema.
func privateDatabase(t *testing.T) (string, *sql.DB) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "private.sqlite")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	migrate := exec.CommandContext(t.Context(), "goose", "-dir", "../../db/migrations", "-env=none", "sqlite3", path, "up")
	if out, err := migrate.CombinedOutput(); err != nil {
		t.Fatalf("migrate private database: %v: %s", err, out)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return path, db
}

// rowCount reads the result of an aggregate test query.
func rowCount(t *testing.T, db *sql.DB, query string) int {
	t.Helper()
	var count int
	if err := db.QueryRowContext(t.Context(), query).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

// TestCommitPreviewAndRepeat verifies that preview is read-only, confirmation
// consumes the validated snapshot, and importing a reordered overlap is a no-op.
func TestCommitPreviewAndRepeat(t *testing.T) {
	path, db := privateDatabase(t)
	credit := fixtureLine("0001", "0005", "-2.50")
	credit[3], credit[35] = "", "Suite Demo"
	credit[51] = "2.375123"
	zero := fixtureLine("1", "0006", "0")
	first := workbook(t, "first.xlsx", [][]any{credit, zero, credit})
	reordered := workbook(t, "reordered.xlsx", [][]any{zero, credit, credit})
	o := testOptions(t)
	o.Target.Path = path

	report, err := Run(t.Context(), []string{first}, o)
	if err != nil || report.Comparison == nil || report.Comparison.New != 2 || report.Committed ||
		rowCount(t, db, "SELECT COUNT(*) FROM orders") != 0 {
		t.Fatalf("preview = %+v, %v; expected two new invoices and no database changes", report, err)
	}
	o.Target.Confirm = func(Report) bool { return false }
	report, err = Run(t.Context(), []string{first}, o)
	if err != nil || report.Committed || rowCount(t, db, "SELECT COUNT(*) FROM import_batches") != 0 {
		t.Fatalf("declined preview = %+v, %v; expected no committed or audited attempt", report, err)
	}
	o.Target.Confirm = func(preview Report) bool {
		// A subsequent file change must not affect the exact staged snapshot.
		if err := os.WriteFile(first, []byte("replacement"), 0600); err != nil {
			t.Fatal(err)
		}
		return preview.Comparison.New == 2
	}
	report, err = Run(t.Context(), []string{first}, o)
	if err != nil || !report.Committed || report.Comparison.New != 2 {
		t.Fatalf("commit = %+v, %v; expected two committed invoices", report, err)
	}
	if got := rowCount(t, db, `
		SELECT COUNT(*) FROM orders o JOIN ship_to_addresses a ON a.address_id = o.ship_to_address_id
		WHERE (o.invoice_no = '0001' AND o.invoice_total = -500 AND o.document_type = 'credit'
		       AND o.sales_source = '' AND a.address3 = 'Suite Demo' AND a.country = 'US')
		   OR (o.invoice_no = '1' AND o.invoice_total = 0 AND o.document_type = 'purchase')
	`); got != 2 {
		t.Fatalf("matched %d/2 imported invoice headers", got)
	}
	o.Target.Confirm = func(Report) bool { return true }
	report, err = Run(t.Context(), []string{reordered}, o)
	if err != nil || !report.Committed || report.Comparison.Unchanged != 2 ||
		rowCount(t, db, "SELECT COUNT(*) FROM order_lines") != 3 ||
		rowCount(t, db, "SELECT COUNT(*) FROM order_lines WHERE unit_price = 2375123") != 2 ||
		rowCount(t, db, "SELECT COUNT(*) FROM import_batches WHERE status = 'committed' AND operator <> ''") != 2 {
		t.Fatalf("repeat = %+v, %v; expected unchanged invoices and exactly three original lines", report, err)
	}
}

// TestCommitRechecksConflicts runs a second commit between preview and approval.
// The first commit must detect the new conflict without inserting its other invoice.
func TestCommitRechecksConflicts(t *testing.T) {
	path, db := privateDatabase(t)
	slow := workbook(t, "slow.xlsx", [][]any{fixtureLine("0001", "A", "5"), fixtureLine("0002", "B", "7")})
	fast := workbook(t, "fast.xlsx", [][]any{fixtureLine("0001", "A", "6")})
	o := testOptions(t)
	o.Target.Path = path
	o.Target.Confirm = func(preview Report) bool {
		other := o
		other.Target.Confirm = func(Report) bool { return true }
		r, err := Run(t.Context(), []string{fast}, other)
		if err != nil || !r.Committed {
			t.Fatalf("intervening commit = %+v, %v", r, err)
		}
		return preview.Comparison.New == 2
	}
	report, err := Run(t.Context(), []string{slow}, o)
	if err != nil || report.Committed || !report.Blocked() || report.Comparison.Conflicting != 1 ||
		rowCount(t, db, "SELECT COUNT(*) FROM orders") != 1 ||
		rowCount(t, db, "SELECT COUNT(*) FROM import_batches WHERE status = 'conflict'") != 1 {
		t.Fatalf("commit after concurrent change = %+v, %v; expected a recorded conflict and no partial inserts", report, err)
	}
}

// TestCommitRollsBackLineFailure proves an insert failure rolls back invoices,
// addresses, salespeople and lines, while recording the failed attempt.
func TestCommitRollsBackLineFailure(t *testing.T) {
	path, db := privateDatabase(t)
	_, err := db.ExecContext(t.Context(), `
		CREATE TRIGGER reject_line BEFORE INSERT ON order_lines
		BEGIN SELECT RAISE(ABORT, 'fixture write failure'); END
	`)
	if err != nil {
		t.Fatal(err)
	}
	input := workbook(t, "input.xlsx", [][]any{fixtureLine("0001", "A", "5")})
	o := testOptions(t)
	o.Target = Target{Path: path, Confirm: func(Report) bool { return true }}
	report, err := Run(t.Context(), []string{input}, o)
	if err == nil || report.Committed {
		t.Fatalf("commit = %+v, %v; expected a write failure", report, err)
	}
	if got := rowCount(t, db, `
		SELECT (SELECT COUNT(*) FROM orders) + (SELECT COUNT(*) FROM order_lines)
		     + (SELECT COUNT(*) FROM ship_to_addresses) + (SELECT COUNT(*) FROM salespeople)
	`); got != 0 {
		t.Fatalf("%d invoice-related rows persisted after rollback", got)
	}
	if got := rowCount(t, db, "SELECT COUNT(*) FROM import_batches WHERE status = 'failed'"); got != 1 {
		t.Fatalf("got %d failed audit rows, want 1", got)
	}
}
