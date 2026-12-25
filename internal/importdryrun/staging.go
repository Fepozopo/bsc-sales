package importdryrun

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
)

const stagingSchema = `
CREATE TABLE invoices (
	batch INTEGER NOT NULL,
	document_key TEXT NOT NULL,
	header TEXT NOT NULL,
	bill TEXT NOT NULL,
	blank_source INTEGER NOT NULL,
	blank_ship_country INTEGER NOT NULL,
	total INTEGER,
	PRIMARY KEY (batch, document_key)
) STRICT, WITHOUT ROWID;

CREATE TABLE lines (
	batch INTEGER NOT NULL,
	document_key TEXT NOT NULL,
	line TEXT NOT NULL,
	extension INTEGER NOT NULL
) STRICT;
CREATE INDEX lines_by_invoice ON lines(batch, document_key);

CREATE VIEW staged_documents AS
SELECT batch, document_key, header ->> 2 AS invoice_no, total AS invoice_total,
       header ->> 24 AS erp_invoice_type,
       -- DM and AD retain their ERP type but are neither purchases nor credits.
       CASE header ->> 24
           WHEN 'IN' THEN 'purchase'
           WHEN 'CM' THEN 'credit'
           WHEN '' THEN CASE WHEN total < 0 THEN 'credit' ELSE 'purchase' END
       END AS document_type,
       header ->> 22 AS sales_order_no, header ->> 23 AS apply_to_invoice_no,
       header ->> 0 AS division_no, header ->> 1 AS sales_source,
       header ->> 3 AS invoice_date, header ->> 4 AS customer_no,
       header ->> 5 AS salesperson_no,
       COALESCE(NULLIF(bill, '') ->> 0, header ->> 6) AS bill_to_name,
       COALESCE(NULLIF(bill, '') ->> 1, header ->> 7) AS bill_to_address1,
       COALESCE(NULLIF(bill, '') ->> 2, header ->> 8) AS bill_to_address2,
       COALESCE(NULLIF(bill, '') ->> 3, header ->> 9) AS bill_to_address3,
       COALESCE(NULLIF(bill, '') ->> 4, header ->> 10) AS bill_to_city,
       COALESCE(NULLIF(bill, '') ->> 5, header ->> 11) AS bill_to_state,
       COALESCE(NULLIF(bill, '') ->> 6, header ->> 12) AS bill_to_zip,
       COALESCE(NULLIF(bill, '') ->> 7, header ->> 13) AS bill_to_country,
       header ->> 14 AS ship_to_name, header ->> 15 AS address1, header ->> 16 AS address2,
       header ->> 17 AS address3, header ->> 18 AS city, header ->> 19 AS state,
       header ->> 20 AS zip, header ->> 21 AS country
FROM invoices;
`

// auditHistory counts country/ZIP candidates without inferring a country from ZIP
// or claiming that a ZIP has a matching centroid in the eventual production map.
func auditHistory(ctx context.Context, db *sql.DB) (*History, error) {
	var h History
	err := db.QueryRowContext(ctx, `
		WITH locations AS (
			SELECT country, upper(state) AS state, zip
			FROM staged_documents WHERE batch = ?1
		), candidates AS (
			SELECT country, state GLOB '[A-Z][A-Z]' AND
			      (zip GLOB '[0-9][0-9][0-9][0-9][0-9]' OR
			       zip GLOB '[0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9]' OR
			       zip GLOB '[0-9][0-9][0-9][0-9][0-9]-[0-9][0-9][0-9][0-9]') AS valid_zip
			FROM locations
		)
		SELECT (SELECT COUNT(*) FROM (
		            SELECT header ->> 4 FROM invoices WHERE batch = ?1 GROUP BY header ->> 4
		            HAVING COUNT(DISTINCT header ->> 0) > 1
		       )),
		       COUNT(*) FILTER (WHERE country = 'US' AND valid_zip),
		       COUNT(*) FILTER (WHERE country = 'US' AND NOT valid_zip),
		       COUNT(*) FILTER (WHERE country NOT IN ('', 'US'))
		FROM candidates
	`, incomingBatch).Scan(&h.CustomersAcrossDivisions, &h.USZipCandidates, &h.USWithoutUsableZIP, &h.NonUSShipTo)
	return &h, err
}

// stage writes normalized invoices and lines to scratch storage and calculates
// each total after the entire batch has been read, including cross-file lines.
// It returns database, workbook, and cleanup errors.
func stage(ctx context.Context, db *sql.DB, scratch string, paths []string, o Options, report *Report) (err error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() {
		// The transaction may already have committed or rolled back on cancellation.
		if rollbackErr := tx.Rollback(); rollbackErr != nil && !errors.Is(rollbackErr, sql.ErrTxDone) {
			err = errors.Join(err, fmt.Errorf("roll back workbook staging: %w", rollbackErr))
		}
	}()
	if err := stageWorkbooks(ctx, tx, scratch, paths, o, report); err != nil {
		return err
	}
	if report.ErrorCount != 0 {
		return nil
	}
	var mixedLayouts bool
	if err := tx.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM staged_documents GROUP BY batch, invoice_no
			HAVING min(erp_invoice_type) = '' AND max(erp_invoice_type) <> ''
		)
	`).Scan(&mixedLayouts); err != nil {
		return fmt.Errorf("check legacy invoice overlap: %w", err)
	}
	if mixedLayouts {
		report.addIssue(Sheet{}, 0, "invoice number occurs in both a legacy and revised layout in the same batch")
		return nil
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE invoices SET total = (
			SELECT SUM(extension) FROM lines
			WHERE lines.batch = invoices.batch AND lines.document_key = invoices.document_key
		)
	`); err != nil {
		return fmt.Errorf("calculate invoice totals: %w", err)
	}
	return tx.Commit()
}

// stageWorkbooks streams baseline and incoming workbooks into tx, recording
// validation issues in report. It closes its statements before the caller can
// commit, so a statement close failure can still block the batch.
func stageWorkbooks(ctx context.Context, tx *sql.Tx, scratch string, paths []string, o Options, report *Report) (err error) {
	// A conditional upsert rejects conflicting headers but lets one populated
	// bill-to snapshot replace an entirely blank one, regardless of line order.
	invoice, err := tx.PrepareContext(ctx, `
		INSERT INTO invoices(batch, document_key, header, bill, blank_source, blank_ship_country)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(batch, document_key) DO UPDATE SET bill = COALESCE(NULLIF(invoices.bill, ''), excluded.bill)
		WHERE invoices.header = excluded.header
		  AND (invoices.bill = excluded.bill OR invoices.bill = '' OR excluded.bill = '')
	`)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := invoice.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("close staging invoice statement: %w", closeErr))
		}
	}()
	line, err := tx.PrepareContext(ctx, `
		INSERT INTO lines(batch, document_key, line, extension) VALUES (?, ?, ?, ?)
	`)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := line.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("close staging line statement: %w", closeErr))
		}
	}()

	for batch, files := range [2][]string{o.Baseline, paths} {
		for _, path := range files {
			write := func(sheet Sheet, row int, item normalizedLine) error {
				result, err := invoice.ExecContext(ctx, batch, item.key, item.header, item.bill, item.blankSource, item.blankShipCountry)
				if err != nil {
					return err
				}
				matched, err := result.RowsAffected()
				if err != nil {
					return err
				}
				if matched == 0 {
					var header, bill string
					if err := tx.QueryRowContext(ctx, `SELECT header, bill FROM invoices WHERE batch = ? AND document_key = ?`,
						batch, item.key).Scan(&header, &bill); err != nil {
						return err
					}
					differences, err := differingFields(header, item.header, bill, item.bill)
					if err != nil {
						return err
					}
					report.addIssue(sheet, row, "invoice fields disagree: "+differences)
					return nil
				}
				_, err = line.ExecContext(ctx, batch, item.key, item.line, item.extension)
				return err
			}
			if err := readWorkbook(ctx, path, scratch, o, batch == baselineBatch, report, write); err != nil {
				return fmt.Errorf("stage workbook: %w", err)
			}
		}
	}
	return nil
}

// differingFields lists canonical labels whose staged invoice values differ.
// Diagnostics name the columns without disclosing either value.
func differingFields(first, next, firstBill, nextBill string) (string, error) {
	var a, b [headerSize]string
	if err := json.Unmarshal([]byte(first), &a); err != nil {
		return "", err
	}
	if err := json.Unmarshal([]byte(next), &b); err != nil {
		return "", err
	}
	var names []string
	for i := range a {
		if a[i] != b[i] {
			field := i
			if i >= itemCode {
				field += salesOrder - itemCode
			}
			names = append(names, fields[field])
		}
	}
	if firstBill != "" && nextBill != "" && firstBill != nextBill {
		names = append(names, "bill-to details")
	}
	return strings.Join(names, ", "), nil
}

// compare reads both staged batches, comparing full normalized headers and the
// multiplicity of every normalized line, independent of the source row order.
// It returns an error if the comparison or its read-only connection cleanup fails.
func compare(ctx context.Context, dbPath string) (*Comparison, error) {
	path, err := filepath.Abs(dbPath)
	if err != nil {
		return nil, err
	}
	// SQLite's mode=ro enforces read-only access on this connection.
	dsn := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro"}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, err
	}
	var c Comparison
	err = db.QueryRowContext(ctx, `
		WITH overlap AS (
			SELECT incoming.document_key FROM invoices AS incoming
			JOIN invoices AS baseline ON baseline.batch = ?1 AND baseline.document_key = incoming.document_key
			WHERE incoming.batch = ?2
		), differing_lines AS (
			SELECT lines.document_key FROM overlap
			JOIN lines ON lines.document_key = overlap.document_key AND lines.batch IN (?1, ?2)
			GROUP BY lines.document_key, lines.line
			HAVING SUM(CASE WHEN lines.batch = ?2 THEN 1 ELSE -1 END) <> 0
		), baseline_types AS MATERIALIZED (
			SELECT invoice_no, min(erp_invoice_type) AS first_type, max(erp_invoice_type) AS last_type
			FROM staged_documents WHERE batch = ?1 GROUP BY invoice_no
		), results AS (
			SELECT CASE
				WHEN (d.erp_invoice_type = '' AND b.last_type <> '')
				  OR (d.erp_invoice_type <> '' AND b.first_type = '')
				  OR incoming.header <> baseline.header OR incoming.bill <> baseline.bill
				     OR incoming.document_key IN (SELECT document_key FROM differing_lines)
					THEN 'conflict'
				WHEN baseline.document_key IS NULL THEN 'new'
				ELSE 'unchanged'
			END AS status, incoming.total, incoming.blank_source, incoming.blank_ship_country,
			d.document_type
			FROM invoices AS incoming
			JOIN staged_documents d USING (batch, document_key)
			LEFT JOIN invoices AS baseline ON baseline.batch = ?1 AND baseline.document_key = incoming.document_key
			LEFT JOIN baseline_types b ON b.invoice_no = d.invoice_no
			WHERE incoming.batch = ?2
		)
		SELECT COUNT(*) FILTER (WHERE status = 'new'),
		       COUNT(*) FILTER (WHERE status = 'unchanged'),
		       COUNT(*) FILTER (WHERE status = 'conflict'),
		       COUNT(*) FILTER (WHERE document_type = 'credit'),
		       COUNT(*) FILTER (WHERE document_type = 'purchase'),
		       COUNT(*) FILTER (WHERE total = 0),
		       COUNT(*) FILTER (WHERE blank_source),
		       COUNT(*) FILTER (WHERE blank_ship_country)
		FROM results
	`, baselineBatch, incomingBatch).Scan(
		&c.New, &c.Unchanged, &c.Conflicting, &c.Credits, &c.Purchases,
		&c.ZeroTotal, &c.BlankSalesSource, &c.BlankShipToCountry,
	)
	if err != nil {
		err = fmt.Errorf("compare staged invoices: %w", err)
	}
	if closeErr := db.Close(); closeErr != nil {
		err = errors.Join(err, fmt.Errorf("close staging comparison database: %w", closeErr))
	}
	if err != nil {
		return nil, err
	}
	return &c, nil
}
