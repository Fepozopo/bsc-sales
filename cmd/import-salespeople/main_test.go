package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestDirectoryImport checks preview, confirmation, exact text keys, blank
// names, duplicate rejection, and idempotence through the CLI entry point.
func TestDirectoryImport(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "history #1.sqlite")
	migrate := exec.CommandContext(t.Context(), "goose", "-dir", "../../db/migrations", "-env=none", "sqlite3", dbPath, "up")
	if out, err := migrate.CombinedOutput(); err != nil {
		t.Fatalf("migrate test database: %v\n%s", err, out)
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	seed, err := os.ReadFile("../../internal/web/testdata/seed.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), string(seed)+`
		UPDATE salespeople SET name = salesperson_no WHERE salesperson_no IN ('007', 'NW024');
		INSERT INTO salespeople VALUES ('Keep', 'Keep This Name');
	`); err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(dir, "salespersons.csv")
	const directory = "\ufeffSalesperson No.,Name\r\n007,\"Rivera, Alex\"\r\n012,Morgan Green\r\nNW024,\r\n0aZ,Agency\r\n"
	if err := os.WriteFile(path, []byte(directory), 0600); err != nil {
		t.Fatal(err)
	}

	// invoke exercises the same entry point as the executable with scripted confirmation.
	invoke := func(confirmation string, flags ...string) (report, int, string) {
		t.Helper()
		args := append([]string{"-database", dbPath}, flags...)
		var stdout, stderr bytes.Buffer
		status := run(t.Context(), append(args, path), strings.NewReader(confirmation), &stdout, &stderr)
		var got report
		if status == 0 {
			if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
				t.Fatalf("decode report: %v; stdout = %s", err, &stdout)
			}
		}
		return got, status, stderr.String()
	}

	want := report{Rows: 4, BlankNames: 1, Inserted: 1, Filled: 1, Renamed: 1, UnnamedCodes: 1, UnnamedDocuments: 3}
	for _, flags := range [][]string{nil, {"-commit"}} {
		if got, status, stderr := invoke("no\n", flags...); status != 0 || got != want {
			t.Fatalf("preview with %v = %+v, status %d, stderr %s; want %+v", flags, got, status, stderr, want)
		}
	}
	requireDirectoryNames(t, db, map[string]string{"007": "007", "012": "Morgan Chen", "NW024": "NW024", "Keep": "Keep This Name"})

	want.Committed = true
	if got, status, stderr := invoke("commit\n", "-commit"); status != 0 || got != want {
		t.Fatalf("commit = %+v, status %d, stderr %s; want %+v", got, status, stderr, want)
	}
	names := map[string]string{"007": "Rivera, Alex", "012": "Morgan Green", "NW024": "NW024", "0aZ": "Agency", "Keep": "Keep This Name"}
	requireDirectoryNames(t, db, names)

	want = report{Rows: 4, BlankNames: 1, Unchanged: 3, UnnamedCodes: 1, UnnamedDocuments: 3}
	if got, status, stderr := invoke("", "-commit"); status != 0 || got != want {
		t.Fatalf("repeat = %+v, status %d, stderr %s; want %+v", got, status, stderr, want)
	}
	if err := os.WriteFile(path, []byte(directory+"007,Different Name\r\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, status, stderr := invoke("commit\n", "-commit"); status != 2 || !strings.Contains(stderr, "duplicate salesperson code") {
		t.Fatalf("duplicate input: status %d, stderr %s", status, stderr)
	}
	requireDirectoryNames(t, db, names)
}

// requireDirectoryNames verifies the full persisted directory, including
// preservation of names not included in an import.
func requireDirectoryNames(t *testing.T, db *sql.DB, want map[string]string) {
	t.Helper()
	rows, err := db.QueryContext(t.Context(), "SELECT salesperson_no, name FROM salespeople")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	count := 0
	for rows.Next() {
		var code, name string
		if err := rows.Scan(&code, &name); err != nil {
			t.Fatal(err)
		}
		if expected, ok := want[code]; !ok || name != expected {
			t.Errorf("code %q has name %q, want %q", code, name, expected)
		}
		count++
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if count != len(want) {
		t.Errorf("directory has %d rows, want %d", count, len(want))
	}
}
