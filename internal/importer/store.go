package importer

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
// the dry-run report and approves committing the exact staged batch. A commit
// requires either a CompleteThrough date or an explicit NoCoverageChange.
type Target struct {
	Path             string
	Confirm          func(Report) bool
	CompleteThrough  string
	NoCoverageChange bool
}

// auditSource records the input's file, sheet, and reviewed mapping without cell data.
type auditSource struct {
	File    string         `json:"file"`
	Sheet   string         `json:"sheet"`
	Mapping map[string]int `json:"mapping"`
}

// loadTarget previews against the target read-only, then optionally commits under
// a new write lock. The source workbooks are never reopened after confirmation.
// It reports cleanup errors without changing whether the batch was committed.
func loadTarget(ctx context.Context, target Target, stagePath string, report *Report, started time.Time) error {
	db, err := openTarget(ctx, target.Path, stagePath, false)
	if err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return errors.Join(err, db.Close())
	}
	report.Comparison, err = compareTarget(ctx, tx)
	if err == nil && !report.Blocked() {
		report.Linkage, err = previewLinkage(ctx, tx, targetDocuments)
	}
	if closeErr := errors.Join(tx.Rollback(), db.Close()); err != nil || closeErr != nil {
		return errors.Join(err, closeErr)
	}
	if report.Blocked() || target.Confirm == nil || !target.Confirm(*report) {
		return nil
	}

	db, err = openTarget(ctx, target.Path, stagePath, true)
	if err != nil {
		return err
	}
	err = commitTarget(ctx, db, report, started)
	if closeErr := db.Close(); closeErr != nil {
		if report.Committed {
			return fmt.Errorf("batch committed, but closing the target database failed: %w", closeErr)
		}
		err = errors.Join(err, fmt.Errorf("close target database: %w", closeErr))
	}
	return err
}

// openTarget attaches the validated staging database in read-only mode. The write
// connection uses BEGIN IMMEDIATE so the conflict check and insert share a write lock.
// The caller owns the returned pool; an attach failure closes it before returning.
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
		if closeErr := db.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("close target database after attach failure: %w", closeErr))
		}
		return nil, err
	}
	return db, nil
}

// attachStage exposes the validated incoming documents and lines through
// connection-local views for comparison and insertion.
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
		SELECT * FROM staged.staged_documents WHERE batch = 1;

		CREATE TEMP VIEW incoming_lines AS
		SELECT document_key, line ->> 0 AS item_code, line ->> 1 AS item_code_desc,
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
			SELECT i.document_key, o.order_id,
			       (i.division_no, i.sales_source, i.invoice_date, i.customer_no,
			        i.salesperson_no, i.bill_to_name, i.bill_to_address1, i.bill_to_address2,
			        i.bill_to_address3, i.bill_to_city, i.bill_to_state, i.bill_to_zip, i.bill_to_country,
			        i.ship_to_name, i.address1, i.address2, i.address3, i.city, i.state, i.zip, i.country,
			        i.document_type, i.invoice_total, i.sales_order_no, i.apply_to_invoice_no)
			       IS NOT
			       (o.division_no, o.sales_source, o.invoice_date, o.customer_no,
			        o.salesperson_no, o.bill_to_name, o.bill_to_address1, o.bill_to_address2,
			        o.bill_to_address3, o.bill_to_city, o.bill_to_state, o.bill_to_zip, o.bill_to_country,
			        o.ship_to_name, a.address1, a.address2, a.address3, a.city, a.state, a.zip, a.country,
			        o.document_type, o.invoice_total, o.sales_order_no, o.apply_to_invoice_no) AS changed_header
			FROM incoming_orders i
			JOIN orders o USING (invoice_no, erp_invoice_type)
			JOIN ship_to_addresses a ON a.address_id = o.ship_to_address_id
		), overlap_lines AS (
			SELECT i.document_key, i.item_code, i.item_code_desc, i.quantity_shipped, i.unit_price,
			       i.extension_amount, 1 AS delta
			FROM overlap o CROSS JOIN incoming_lines i ON i.document_key = o.document_key
			UNION ALL
			SELECT o.document_key, l.item_code, l.item_code_desc, l.quantity_shipped, l.unit_price,
			       l.extension_amount, -1 AS delta
			FROM overlap o CROSS JOIN order_lines l ON l.order_id = o.order_id
		), changed_lines AS (
			SELECT document_key FROM overlap_lines
			GROUP BY document_key, item_code, item_code_desc, quantity_shipped, unit_price, extension_amount
			HAVING SUM(delta) <> 0
		), results AS (
			SELECT i.*, CASE
				-- A legacy row lacks type evidence; do not guess whether a revised
				-- document with the same displayed number replaces it.
				WHEN EXISTS (
					SELECT 1 FROM orders old WHERE old.invoice_no = i.invoice_no
					AND old.erp_invoice_type <> i.erp_invoice_type
					AND (old.erp_invoice_type = '' OR i.erp_invoice_type = '')
				) OR o.changed_header OR c.document_key IS NOT NULL THEN 'conflict'
				WHEN o.order_id IS NULL THEN 'new'
				ELSE 'unchanged'
			END AS status
			FROM incoming_orders i
			LEFT JOIN overlap o USING (document_key)
			LEFT JOIN (SELECT DISTINCT document_key FROM changed_lines) c USING (document_key)
		)
		SELECT COUNT(*) FILTER (WHERE status = 'new'),
		       COUNT(*) FILTER (WHERE status = 'unchanged'),
		       COUNT(*) FILTER (WHERE status = 'conflict'),
		       COUNT(*) FILTER (WHERE document_type = 'credit'),
		       COUNT(*) FILTER (WHERE document_type = 'purchase'),
		       COUNT(*) FILTER (WHERE invoice_total = 0),
		       COUNT(*) FILTER (WHERE sales_source = ''),
		       COUNT(*) FILTER (WHERE country = '')
		FROM results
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
	audit := batchAudit{
		operator: operator.Username, started: started, sources: string(sourceJSON),
		completeThrough: report.CompleteThrough,
	}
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

// writeInvoices holds the write lock from the conflict recheck through commit
// and returns any rollback failure along with the import error.
func writeInvoices(ctx context.Context, db *sql.DB, report *Report, audit batchAudit) (err error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() {
		// The transaction may already have committed or rolled back on cancellation.
		if rollbackErr := tx.Rollback(); rollbackErr != nil && !errors.Is(rollbackErr, sql.ErrTxDone) {
			err = errors.Join(err, fmt.Errorf("roll back invoice batch: %w", rollbackErr))
		}
	}()
	c, err := compareTarget(ctx, tx)
	if err != nil {
		return err
	}
	report.Comparison = c
	report.Linkage = nil
	if report.Blocked() {
		return nil
	}
	report.Linkage, err = previewLinkage(ctx, tx, targetDocuments)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, insertIncoming); err != nil {
		return fmt.Errorf("insert invoice batch: %w", err)
	}
	if _, err := tx.ExecContext(ctx, storeLinkage); err != nil {
		return fmt.Errorf("store credit links and sales-source permissions: %w", err)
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

// batchAudit identifies the operator, staged source manifest, and coverage assertion.
type batchAudit struct {
	operator        string
	started         time.Time
	sources         string
	completeThrough string
}

// record stores the operator, timestamps, mapping and counts. Only a committed
// audit row can carry a coverage date.
func (a batchAudit) record(ctx context.Context, db auditWriter, status string, c Comparison) error {
	var coverage string
	if status == "committed" {
		coverage = a.completeThrough
	}
	_, err := db.ExecContext(ctx, `
		INSERT INTO import_batches (
			operator, started_at, completed_at, sources, status, new_invoices, unchanged_invoices,
			conflicting_invoices, complete_through
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, NULLIF(?, ''))
	`, a.operator, a.started.UTC().Format(time.RFC3339Nano), time.Now().UTC().Format(time.RFC3339Nano),
		a.sources, status, c.New, c.Unchanged, c.Conflicting, coverage)
	return err
}

const insertIncoming = `
CREATE TEMP TABLE new_documents (document_key TEXT PRIMARY KEY) STRICT, WITHOUT ROWID;
INSERT INTO new_documents
SELECT i.document_key FROM incoming_orders i
WHERE NOT EXISTS (
	SELECT 1 FROM orders o WHERE (o.invoice_no, o.erp_invoice_type) = (i.invoice_no, i.erp_invoice_type)
);

INSERT INTO salespeople (salesperson_no, name)
SELECT DISTINCT i.salesperson_no, i.salesperson_no
FROM incoming_orders i JOIN new_documents n USING (document_key)
WHERE 1
ON CONFLICT (salesperson_no) DO NOTHING;

INSERT INTO ship_to_addresses (address1, address2, address3, city, state, zip, country)
SELECT DISTINCT i.address1, i.address2, i.address3, i.city, i.state, i.zip, i.country
FROM incoming_orders i JOIN new_documents n USING (document_key)
WHERE 1
ON CONFLICT (address1, address2, address3, city, state, zip, country) DO NOTHING;

INSERT INTO orders (
	invoice_no, invoice_date, customer_no, bill_to_name, salesperson_no, ship_to_address_id,
	ship_to_name, document_type, division_no, sales_source, bill_to_address1, bill_to_address2,
	bill_to_address3, bill_to_city, bill_to_state, bill_to_zip, bill_to_country, invoice_total,
	erp_invoice_type, sales_order_no, apply_to_invoice_no, effective_sales_source
)
SELECT i.invoice_no, i.invoice_date, i.customer_no, i.bill_to_name, i.salesperson_no, a.address_id,
       i.ship_to_name, i.document_type, i.division_no, i.sales_source, i.bill_to_address1, i.bill_to_address2,
       i.bill_to_address3, i.bill_to_city, i.bill_to_state, i.bill_to_zip, i.bill_to_country, i.invoice_total,
       i.erp_invoice_type, i.sales_order_no, i.apply_to_invoice_no, i.sales_source
FROM incoming_orders i
JOIN new_documents n USING (document_key)
JOIN ship_to_addresses a
  ON (a.address1, a.address2, a.address3, a.city, a.state, a.zip, a.country) =
     (i.address1, i.address2, i.address3, i.city, i.state, i.zip, i.country);

INSERT INTO order_lines (order_id, item_code, item_code_desc, quantity_shipped, unit_price, extension_amount)
SELECT o.order_id, i.item_code, i.item_code_desc, i.quantity_shipped, i.unit_price, i.extension_amount
FROM new_documents n
CROSS JOIN incoming_orders d ON d.document_key = n.document_key
CROSS JOIN orders o ON (o.invoice_no, o.erp_invoice_type) = (d.invoice_no, d.erp_invoice_type)
CROSS JOIN incoming_lines i ON i.document_key = n.document_key;
`
