package importdryrun

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
)

const stagingSchema = `
CREATE TABLE invoices (
	batch INTEGER NOT NULL,
	number TEXT NOT NULL,
	header TEXT NOT NULL,
	blank_source INTEGER NOT NULL,
	blank_ship_country INTEGER NOT NULL,
	total INTEGER,
	PRIMARY KEY (batch, number)
) STRICT, WITHOUT ROWID;

CREATE TABLE lines (
	batch INTEGER NOT NULL,
	number TEXT NOT NULL,
	line TEXT NOT NULL,
	extension INTEGER NOT NULL
) STRICT;
CREATE INDEX lines_by_invoice ON lines(batch, number);
`

// auditHistory counts country/ZIP candidates without inferring a country from ZIP
// or claiming that a ZIP has a matching centroid in the eventual production map.
func auditHistory(ctx context.Context, db *sql.DB) (*History, error) {
	var h History
	err := db.QueryRowContext(ctx, `
		WITH locations AS (
			SELECT header ->> 21 AS country,
			       upper(header ->> 19) AS state,
			       header ->> 20 AS zip
			FROM invoices WHERE batch = ?1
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
func stage(ctx context.Context, db *sql.DB, scratch string, paths []string, o Options, report *Report) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// The conditional upsert detects a header disagreement without holding all
	// invoice headers in Go. A matching header leaves the normalized data intact.
	invoice, err := tx.PrepareContext(ctx, `
		INSERT INTO invoices(batch, number, header, blank_source, blank_ship_country)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(batch, number) DO UPDATE SET header = excluded.header
		WHERE invoices.header = excluded.header
	`)
	if err != nil {
		return err
	}
	defer invoice.Close()
	line, err := tx.PrepareContext(ctx, `
		INSERT INTO lines(batch, number, line, extension) VALUES (?, ?, ?, ?)
	`)
	if err != nil {
		return err
	}
	defer line.Close()

	for batch, files := range [2][]string{o.Baseline, paths} {
		for _, path := range files {
			write := func(sheet Sheet, row int, item normalizedLine) error {
				result, err := invoice.ExecContext(ctx, batch, item.number, item.header, item.blankSource, item.blankShipCountry)
				if err != nil {
					return err
				}
				matched, err := result.RowsAffected()
				if err != nil {
					return err
				}
				if matched == 0 {
					var header string
					if err := tx.QueryRowContext(ctx, `SELECT header FROM invoices WHERE batch = ? AND number = ?`,
						batch, item.number).Scan(&header); err != nil {
						return err
					}
					differences, err := differingFields(header, item.header)
					if err != nil {
						return err
					}
					report.addIssue(sheet, row, "invoice fields disagree: "+differences)
					return nil
				}
				_, err = line.ExecContext(ctx, batch, item.number, item.line, item.extension)
				return err
			}
			if err := readWorkbook(ctx, path, scratch, o, batch == baselineBatch, report, write); err != nil {
				return fmt.Errorf("stage workbook: %w", err)
			}
		}
	}
	if report.ErrorCount != 0 {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE invoices SET total = (
			SELECT SUM(extension) FROM lines
			WHERE lines.batch = invoices.batch AND lines.number = invoices.number
		)
	`); err != nil {
		return fmt.Errorf("calculate invoice totals: %w", err)
	}
	return tx.Commit()
}

// differingFields lists canonical labels whose staged invoice values differ.
// Diagnostics name the columns without disclosing either value.
func differingFields(first, next string) (string, error) {
	var a, b [itemCode]string
	if err := json.Unmarshal([]byte(first), &a); err != nil {
		return "", err
	}
	if err := json.Unmarshal([]byte(next), &b); err != nil {
		return "", err
	}
	var names []string
	for i := range a {
		if a[i] != b[i] {
			names = append(names, fields[i])
		}
	}
	return strings.Join(names, ", "), nil
}

// compare reads both staged batches, comparing full normalized headers and the
// multiplicity of every normalized line, independent of the source row order.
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
	defer db.Close()
	var c Comparison
	err = db.QueryRowContext(ctx, `
		WITH overlap AS (
			SELECT incoming.number FROM invoices AS incoming
			JOIN invoices AS baseline ON baseline.batch = ?1 AND baseline.number = incoming.number
			WHERE incoming.batch = ?2
		), differing_lines AS (
			SELECT lines.number FROM overlap
			JOIN lines ON lines.number = overlap.number AND lines.batch IN (?1, ?2)
			GROUP BY lines.number, lines.line
			HAVING SUM(CASE WHEN lines.batch = ?2 THEN 1 ELSE -1 END) <> 0
		), results AS (
			SELECT CASE
				WHEN baseline.number IS NULL THEN 'new'
				WHEN incoming.header <> baseline.header OR incoming.number IN (SELECT number FROM differing_lines)
					THEN 'conflict'
				ELSE 'unchanged'
			END AS status, incoming.total, incoming.blank_source, incoming.blank_ship_country
			FROM invoices AS incoming
			LEFT JOIN invoices AS baseline ON baseline.batch = ?1 AND baseline.number = incoming.number
			WHERE incoming.batch = ?2
		)
		SELECT COUNT(*) FILTER (WHERE status = 'new'),
		       COUNT(*) FILTER (WHERE status = 'unchanged'),
		       COUNT(*) FILTER (WHERE status = 'conflict'),
		       COUNT(*) FILTER (WHERE total < 0),
		       COUNT(*) FILTER (WHERE total >= 0),
		       COUNT(*) FILTER (WHERE total = 0),
		       COUNT(*) FILTER (WHERE blank_source),
		       COUNT(*) FILTER (WHERE blank_ship_country)
		FROM results
	`, baselineBatch, incomingBatch).Scan(
		&c.New, &c.Unchanged, &c.Conflicting, &c.Credits, &c.Purchases,
		&c.ZeroTotal, &c.BlankSalesSource, &c.BlankShipToCountry,
	)
	if err != nil {
		return nil, fmt.Errorf("compare staged invoices: %w", err)
	}
	return &c, nil
}
