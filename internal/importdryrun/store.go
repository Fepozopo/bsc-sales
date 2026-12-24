package importdryrun

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os/user"
	"path/filepath"
	"time"
)

// Target selects a migrated private database. Confirm, when provided, receives
// the dry-run report and approves committing the exact staged batch.
type Target struct {
	Path    string
	Confirm func(Report) bool
}

// auditSource records the input's file, sheet, and reviewed mapping without cell data.
type auditSource struct {
	File    string         `json:"file"`
	Sheet   string         `json:"sheet"`
	Mapping map[string]int `json:"mapping"`
}

// loadTarget previews against the target read-only, then optionally commits under
// a new write lock. The source workbooks are never reopened after confirmation.
func loadTarget(ctx context.Context, target Target, stagePath string, report *Report, started time.Time) error {
	db, err := openTarget(ctx, target.Path, stagePath, false)
	if err != nil {
		return err
	}
	report.Comparison, err = compareTarget(ctx, db)
	if closeErr := db.Close(); err != nil || closeErr != nil {
		return errors.Join(err, closeErr)
	}
	if report.Blocked() || target.Confirm == nil || !target.Confirm(*report) {
		return nil
	}

	db, err = openTarget(ctx, target.Path, stagePath, true)
	if err != nil {
		return err
	}
	defer db.Close()
	return commitTarget(ctx, db, report, started)
}

// openTarget attaches the validated staging database in read-only mode. The write
// connection uses BEGIN IMMEDIATE so the conflict check and insert share a write lock.
func openTarget(ctx context.Context, filename, staging string, write bool) (*sql.DB, error) {
	mode := "mode=ro"
	if write {
		mode = "mode=rw&_txlock=immediate&_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)"
	}
	path, err := filepath.Abs(filename)
	if err != nil {
		return nil, err
	}
	dsn := url.URL{Scheme: "file", Path: path, RawQuery: mode}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if err := attachStage(ctx, db, staging); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

// attachStage projects validated tuples into typed SQLite columns for both
// comparison and insertion. Tuple positions follow fields.go; batch 1 is incoming.
// All views are local to this database connection.
func attachStage(ctx context.Context, db *sql.DB, filename string) error {
	path, err := filepath.Abs(filename)
	if err != nil {
		return err
	}
	dsn := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro"}
	if _, err := db.ExecContext(ctx, `ATTACH DATABASE ? AS staged`, dsn.String()); err != nil {
		return fmt.Errorf("attach validated batch: %w", err)
	}
	_, err = db.ExecContext(ctx, `
		CREATE TEMP VIEW incoming_orders AS
		SELECT number AS invoice_no, total AS invoice_total,
		       CASE WHEN total < 0 THEN 'credit' ELSE 'purchase' END AS document_type,
		       header ->> 0 AS division_no, header ->> 1 AS sales_source,
		       header ->> 3 AS invoice_date, header ->> 4 AS customer_no,
		       header ->> 5 AS salesperson_no, header ->> 6 AS bill_to_name,
		       header ->> 7 AS bill_to_address1, header ->> 8 AS bill_to_address2,
		       header ->> 9 AS bill_to_address3, header ->> 10 AS bill_to_city,
		       header ->> 11 AS bill_to_state, header ->> 12 AS bill_to_zip,
		       header ->> 13 AS bill_to_country, header ->> 14 AS ship_to_name,
		       header ->> 15 AS address1, header ->> 16 AS address2, header ->> 17 AS address3,
		       header ->> 18 AS city, header ->> 19 AS state, header ->> 20 AS zip,
		       header ->> 21 AS country
		FROM staged.invoices
		WHERE batch = 1;

		CREATE TEMP VIEW incoming_lines AS
		SELECT number AS invoice_no, line ->> 0 AS item_code, line ->> 1 AS item_code_desc,
		       CAST(line ->> 2 AS INTEGER) AS quantity_shipped,
		       CAST(line ->> 3 AS INTEGER) AS unit_price, extension AS extension_amount
		FROM staged.lines
		WHERE batch = 1
	`)
	return err
}

// targetQueryer is the query surface shared by the read-only preview and write transaction.
type targetQueryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// compareTarget compares the stored normalized columns and the full bag of lines
// for overlapping invoices. It does not depend on line ordering or string escaping.
func compareTarget(ctx context.Context, db targetQueryer) (*Comparison, error) {
	var c Comparison
	err := db.QueryRowContext(ctx, `
		WITH overlap AS MATERIALIZED (
			SELECT i.invoice_no, o.order_id,
			       (i.division_no, i.sales_source, i.invoice_date, i.customer_no,
			        i.salesperson_no, i.bill_to_name, i.bill_to_address1, i.bill_to_address2,
			        i.bill_to_address3, i.bill_to_city, i.bill_to_state, i.bill_to_zip, i.bill_to_country,
			        i.ship_to_name, i.address1, i.address2, i.address3, i.city, i.state, i.zip, i.country,
			        i.document_type, i.invoice_total)
			       IS NOT
			       (o.division_no, o.sales_source, o.invoice_date, o.customer_no,
			        o.salesperson_no, o.bill_to_name, o.bill_to_address1, o.bill_to_address2,
			        o.bill_to_address3, o.bill_to_city, o.bill_to_state, o.bill_to_zip, o.bill_to_country,
			        o.ship_to_name, a.address1, a.address2, a.address3, a.city, a.state, a.zip, a.country,
			        o.document_type, o.invoice_total) AS changed_header
			FROM incoming_orders i
			JOIN orders o ON o.invoice_no = i.invoice_no
			JOIN ship_to_addresses a ON a.address_id = o.ship_to_address_id
		), overlap_lines AS (
			SELECT i.invoice_no, i.item_code, i.item_code_desc, i.quantity_shipped, i.unit_price,
			       i.extension_amount, 1 AS delta
			FROM overlap o CROSS JOIN incoming_lines i ON i.invoice_no = o.invoice_no
			UNION ALL
			SELECT o.invoice_no, l.item_code, l.item_code_desc, l.quantity_shipped, l.unit_price,
			       l.extension_amount, -1 AS delta
			FROM overlap o CROSS JOIN order_lines l ON l.order_id = o.order_id
		), changed_lines AS (
			SELECT invoice_no FROM overlap_lines
			GROUP BY invoice_no, item_code, item_code_desc, quantity_shipped, unit_price, extension_amount
			HAVING SUM(delta) <> 0
		)
		SELECT COUNT(*) FILTER (WHERE o.order_id IS NULL),
		       COUNT(*) FILTER (WHERE o.order_id IS NOT NULL AND NOT o.changed_header AND c.invoice_no IS NULL),
		       COUNT(*) FILTER (WHERE o.changed_header OR c.invoice_no IS NOT NULL),
		       COUNT(*) FILTER (WHERE i.document_type = 'credit'),
		       COUNT(*) FILTER (WHERE i.document_type = 'purchase'),
		       COUNT(*) FILTER (WHERE i.invoice_total = 0),
		       COUNT(*) FILTER (WHERE i.sales_source = ''),
		       COUNT(*) FILTER (WHERE i.country = '')
		FROM incoming_orders i
		LEFT JOIN overlap o USING (invoice_no)
		LEFT JOIN (SELECT DISTINCT invoice_no FROM changed_lines) c USING (invoice_no)
	`).Scan(&c.New, &c.Unchanged, &c.Conflicting, &c.Credits, &c.Purchases,
		&c.ZeroTotal, &c.BlankSalesSource, &c.BlankShipToCountry)
	if err != nil {
		return nil, fmt.Errorf("compare with migrated database: %w", err)
	}
	return &c, nil
}

// commitTarget atomically inserts all new orders, lines and a success audit row.
// Conflict and failure audit rows are written after the invoice transaction rolls back.
func commitTarget(ctx context.Context, db *sql.DB, report *Report, started time.Time) error {
	operator, err := user.Current()
	if err != nil {
		return fmt.Errorf("identify local import operator: %w", err)
	}
	sources := make([]auditSource, 0, len(report.Sheets))
	for _, sheet := range report.Sheets {
		sources = append(sources, auditSource{sheet.File, sheet.Name, sheet.ValueColumns})
	}
	sourceJSON, _ := json.Marshal(sources)
	audit := batchAudit{operator: operator.Username, started: started, sources: string(sourceJSON)}
	err = writeInvoices(ctx, db, report, audit)
	if err != nil {
		return errors.Join(err, audit.record(context.WithoutCancel(ctx), db, "failed", *report.Comparison))
	}
	if report.Blocked() {
		return audit.record(ctx, db, "conflict", *report.Comparison)
	}
	report.Committed = true
	return nil
}

// writeInvoices holds the write lock from the conflict recheck through commit.
func writeInvoices(ctx context.Context, db *sql.DB, report *Report, audit batchAudit) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	c, err := compareTarget(ctx, tx)
	if err != nil {
		return err
	}
	report.Comparison = c
	if report.Blocked() {
		return nil
	}
	if _, err := tx.ExecContext(ctx, insertIncoming); err != nil {
		return fmt.Errorf("insert invoice batch: %w", err)
	}
	if err := audit.record(ctx, tx, "committed", *c); err != nil {
		return err
	}
	return tx.Commit()
}

// auditWriter is the execution surface for recording an outcome inside or after a transaction.
type auditWriter interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

// batchAudit identifies an approved local run and the staged source manifest.
type batchAudit struct {
	operator string
	started  time.Time
	sources  string
}

// record stores the operator, timestamps, reviewed mapping, and outcome counts.
func (a batchAudit) record(ctx context.Context, db auditWriter, status string, c Comparison) error {
	_, err := db.ExecContext(ctx, `
		INSERT INTO import_batches (
			operator, started_at, completed_at, sources, status, new_invoices, unchanged_invoices, conflicting_invoices
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
	`, a.operator, a.started.UTC().Format(time.RFC3339Nano), time.Now().UTC().Format(time.RFC3339Nano),
		a.sources, status, c.New, c.Unchanged, c.Conflicting)
	return err
}

const insertIncoming = `
CREATE TEMP TABLE new_invoice_numbers (invoice_no TEXT PRIMARY KEY) STRICT, WITHOUT ROWID;
INSERT INTO new_invoice_numbers
SELECT i.invoice_no FROM incoming_orders i
WHERE NOT EXISTS (SELECT 1 FROM orders o WHERE o.invoice_no = i.invoice_no);

INSERT INTO salespeople (salesperson_no, name)
SELECT DISTINCT i.salesperson_no, i.salesperson_no
FROM incoming_orders i JOIN new_invoice_numbers n USING (invoice_no)
WHERE 1
ON CONFLICT (salesperson_no) DO NOTHING;

INSERT INTO ship_to_addresses (address1, address2, address3, city, state, zip, country)
SELECT DISTINCT i.address1, i.address2, i.address3, i.city, i.state, i.zip, i.country
FROM incoming_orders i JOIN new_invoice_numbers n USING (invoice_no)
WHERE 1
ON CONFLICT (address1, address2, address3, city, state, zip, country) DO NOTHING;

INSERT INTO orders (
	invoice_no, invoice_date, customer_no, bill_to_name, salesperson_no, ship_to_address_id,
	ship_to_name, document_type, division_no, sales_source, bill_to_address1, bill_to_address2,
	bill_to_address3, bill_to_city, bill_to_state, bill_to_zip, bill_to_country, invoice_total
)
SELECT i.invoice_no, i.invoice_date, i.customer_no, i.bill_to_name, i.salesperson_no, a.address_id,
       i.ship_to_name, i.document_type, i.division_no, i.sales_source, i.bill_to_address1, i.bill_to_address2,
       i.bill_to_address3, i.bill_to_city, i.bill_to_state, i.bill_to_zip, i.bill_to_country, i.invoice_total
FROM incoming_orders i
JOIN new_invoice_numbers n USING (invoice_no)
JOIN ship_to_addresses a
  ON (a.address1, a.address2, a.address3, a.city, a.state, a.zip, a.country) =
     (i.address1, i.address2, i.address3, i.city, i.state, i.zip, i.country);

INSERT INTO order_lines (order_id, item_code, item_code_desc, quantity_shipped, unit_price, extension_amount)
SELECT o.order_id, i.item_code, i.item_code_desc, i.quantity_shipped, i.unit_price, i.extension_amount
FROM new_invoice_numbers n
CROSS JOIN orders o ON o.invoice_no = n.invoice_no
CROSS JOIN incoming_lines i ON i.invoice_no = n.invoice_no;
`
