// Package access stores Cloudflare account approvals and sales-source grants
// separately from the read-only reporting database.
package access

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/mail"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	_ "modernc.org/sqlite" // Register the SQLite driver used by the server and operator CLI.
)

const schema = `
CREATE TABLE IF NOT EXISTS approved_cloudflare_accounts (
    email TEXT PRIMARY KEY NOT NULL,
    subject TEXT NOT NULL UNIQUE CHECK (subject <> '')
) STRICT;
-- NULL grants all reportable sources; an empty string grants only (Blank).
CREATE TABLE IF NOT EXISTS account_sales_sources (
    email TEXT NOT NULL REFERENCES approved_cloudflare_accounts(email) ON DELETE CASCADE,
    sales_source TEXT,
    UNIQUE (email, sales_source)
) STRICT;
CREATE UNIQUE INDEX IF NOT EXISTS account_all_sales_sources
    ON account_sales_sources (email) WHERE sales_source IS NULL;`

// Store manages operator approvals and their sales-source grants.
type Store struct{ db *sql.DB }

// Open creates or opens an owner-only Cloudflare access database at filename.
// The caller closes the returned store.
func Open(ctx context.Context, filename string) (*Store, error) {
	path, err := filepath.Abs(filename)
	if err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err == nil {
		if err := f.Close(); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, os.ErrExist) {
		return nil, err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		return nil, errors.New("access database must be a regular file with owner-only permissions")
	}
	// Set foreign keys and the busy timeout for every SQLite connection so
	// revocation cascades even when the CLI and server use separate pools.
	dsn := url.URL{Scheme: "file", Path: path, RawQuery: "mode=rw&_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_txlock=immediate"}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, err
	}
	if err := initialize(ctx, db); err != nil {
		return nil, errors.Join(err, db.Close())
	}
	return &Store{db: db}, nil
}

// initialize checks the database before creating the Cloudflare approval schema.
// The transaction leaves legacy and reporting databases untouched.
func initialize(ctx context.Context, db *sql.DB) (err error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { err = rollbackAccessTx(tx, err) }()

	var unrelated bool
	err = tx.QueryRowContext(ctx, `
SELECT EXISTS (SELECT 1 FROM sqlite_schema WHERE type = 'table'
  AND name NOT IN ('approved_cloudflare_accounts', 'account_sales_sources'))`).Scan(&unrelated)
	if err != nil {
		return err
	}
	if unrelated {
		return errors.New("use a new or existing Cloudflare Access database, separate from the legacy access and reporting databases")
	}
	if _, err := tx.ExecContext(ctx, schema); err != nil {
		return err
	}
	return tx.Commit()
}

// Close releases the access database connections.
func (s *Store) Close() error { return s.db.Close() }

// SetApproval binds an email to an operator-confirmed Cloudflare subject when
// approved is true. Revocation removes the approval and its grants.
func (s *Store) SetApproval(ctx context.Context, email, subject string, approved bool) error {
	email = strings.ToLower(strings.TrimSpace(email))
	address, err := mail.ParseAddress(email)
	if err != nil || address.Address != email || address.Name != "" {
		return errors.New("provide a single Cloudflare Access email address")
	}
	if approved {
		if subject == "" || strings.TrimSpace(subject) != subject {
			return errors.New("provide the verified Cloudflare subject")
		}
		result, err := s.db.ExecContext(ctx, `
INSERT INTO approved_cloudflare_accounts(email, subject) VALUES (?, ?)
ON CONFLICT(email) DO UPDATE SET subject = excluded.subject
WHERE approved_cloudflare_accounts.subject = excluded.subject`, email, subject)
		if err != nil {
			return err
		}
		if count, err := result.RowsAffected(); err != nil || count > 0 {
			return err
		}
		return fmt.Errorf("%s is already bound to a different Cloudflare subject; revoke it before replacing it", email)
	}
	_, err = s.db.ExecContext(ctx, `DELETE FROM approved_cloudflare_accounts WHERE email = ?`, email)
	return err
}

// rollbackAccessTx rolls back an unfinished transaction and preserves any
// operation error alongside an unexpected rollback failure.
func rollbackAccessTx(tx *sql.Tx, operationErr error) error {
	err := tx.Rollback()
	if err == nil || errors.Is(err, sql.ErrTxDone) {
		return operationErr
	}
	rollbackErr := fmt.Errorf("roll back access transaction: %w", err)
	if errors.Is(operationErr, sql.ErrNoRows) {
		// Callers treat ErrNoRows as a normal denial; report the cleanup failure instead.
		return rollbackErr
	}
	return errors.Join(operationErr, rollbackErr)
}
