package main

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	_ "modernc.org/sqlite" // Registers the SQLite driver with database/sql.
)

// report describes the proposed changes and coverage after applying the input.
type report struct {
	Rows             int   `json:"csv_rows"`
	BlankNames       int   `json:"blank_names_skipped"`
	Inserted         int   `json:"new_codes"`
	Filled           int   `json:"placeholders_named"`
	Renamed          int   `json:"names_changed"`
	Unchanged        int   `json:"unchanged_names"`
	UnnamedCodes     int   `json:"codes_still_unnamed"`
	UnnamedDocuments int64 `json:"documents_still_unnamed"`
	Committed        bool  `json:"committed"`
}

// readDirectory validates the entire ERP CSV before opening the database.
// The returned map contains nonblank names only, indexed by the original text codes.
func readDirectory(path string) (map[string]string, report, error) {
	var stats report
	file, err := os.Open(path)
	if err != nil {
		return nil, stats, err
	}
	defer func() { _ = file.Close() }()

	input := bufio.NewReader(file)
	if prefix, _ := input.Peek(3); string(prefix) == "\ufeff" {
		_, _ = input.Discard(len(prefix))
	}
	reader := csv.NewReader(input)
	reader.FieldsPerRecord = 2
	header, err := reader.Read()
	if err != nil {
		return nil, stats, fmt.Errorf("read salesperson CSV header: %w", err)
	}
	if header[0] != "Salesperson No." || header[1] != "Name" {
		return nil, stats, errors.New("expected CSV header: Salesperson No.,Name")
	}

	names := make(map[string]string)
	seen := make(map[string]bool)
	for {
		fields, err := reader.Read()
		if err == io.EOF {
			return names, stats, nil
		}
		if err != nil {
			return nil, stats, fmt.Errorf("read salesperson CSV: %w", err)
		}
		line, _ := reader.FieldPos(0)
		code, name := strings.TrimSpace(fields[0]), strings.TrimSpace(fields[1])
		if code == "" || !utf8.ValidString(code) || !utf8.ValidString(name) ||
			strings.ContainsRune(code, 0) || strings.ContainsRune(name, 0) {
			return nil, stats, fmt.Errorf("CSV line %d: expected a nonblank code and valid UTF-8 text", line)
		}
		if seen[code] {
			return nil, stats, fmt.Errorf("CSV line %d: duplicate salesperson code", line)
		}
		seen[code] = true
		stats.Rows++
		if name == "" {
			stats.BlankNames++
		} else {
			names[code] = name
		}
	}
}

// applyDirectory previews or commits the validated directory. Commit mode
// recalculates the report under SQLite's write lock before updating any names.
func applyDirectory(ctx context.Context, path string, names map[string]string, preview report, commit bool) (report, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return report{}, err
	}
	mode := "mode=ro"
	if commit {
		// The SQLite driver starts an immediate write transaction and waits briefly
		// for other imports to release the lock; mode=rw never creates a new file.
		mode = "mode=rw&_txlock=immediate&_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)"
	}
	dsn := url.URL{Scheme: "file", Path: path, RawQuery: mode}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return report{}, err
	}
	defer func() { _ = db.Close() }()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: !commit})
	if err != nil {
		return report{}, fmt.Errorf("open target database: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	stats := report{Rows: preview.Rows, BlankNames: preview.BlankNames, Inserted: len(names)}
	if err := compareDirectory(ctx, tx, names, &stats); err != nil {
		return report{}, fmt.Errorf("compare salesperson directory: %w", err)
	}
	if !commit {
		return stats, nil
	}
	if stats != preview {
		return report{}, errors.New("the database changed after the preview; rerun the import to review the new counts")
	}
	payload, err := json.Marshal(names)
	if err != nil {
		return report{}, err
	}
	// SQLite iterates the object as text keys and values, preserving leading
	// zeros. Skip unchanged rows so repeated imports don't rewrite names.
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO salespeople (salesperson_no, name)
		SELECT key, value FROM json_each(?) WHERE 1
		ON CONFLICT (salesperson_no) DO UPDATE SET name = excluded.name
		WHERE salespeople.name <> excluded.name
	`, string(payload)); err != nil {
		return report{}, fmt.Errorf("upsert salesperson names: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return report{}, fmt.Errorf("commit salesperson names: %w", err)
	}
	stats.Committed = true
	return stats, nil
}

// compareDirectory classifies incoming names and counts codes and stored
// documents that will still have only a salesperson number after the import.
func compareDirectory(ctx context.Context, tx *sql.Tx, names map[string]string, stats *report) error {
	rows, err := tx.QueryContext(ctx, `
		WITH document_counts AS (
			SELECT salesperson_no, COUNT(*) AS documents
			FROM orders GROUP BY salesperson_no
		)
		SELECT s.salesperson_no, s.name, COALESCE(d.documents, 0)
		FROM salespeople s LEFT JOIN document_counts d USING (salesperson_no)
	`)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var code, current string
		var documents int64
		if err := rows.Scan(&code, &current, &documents); err != nil {
			return err
		}
		if name, ok := names[code]; ok {
			stats.Inserted--
			switch {
			case name == current:
				stats.Unchanged++
			case current == code || current == "":
				stats.Filled++
			default:
				stats.Renamed++
			}
			current = name
		}
		if documents > 0 && (current == code || current == "") {
			stats.UnnamedCodes++
			stats.UnnamedDocuments += documents
		}
	}
	return rows.Err()
}
