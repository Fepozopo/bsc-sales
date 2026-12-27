// Package access stores Google account approvals and sign-in state separately
// from the read-only sales database.
package access

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"net/mail"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite" // Register the SQLite driver used by the server and operator CLI.
)

const schema = `
CREATE TABLE IF NOT EXISTS approved_google_accounts (
    email TEXT PRIMARY KEY NOT NULL,
    subject TEXT UNIQUE
) STRICT;
-- NULL grants all reportable sources; an empty string grants only (Blank).
CREATE TABLE IF NOT EXISTS account_sales_sources (
    email TEXT NOT NULL REFERENCES approved_google_accounts(email) ON DELETE CASCADE,
    sales_source TEXT,
    UNIQUE (email, sales_source)
) STRICT;
CREATE UNIQUE INDEX IF NOT EXISTS account_all_sales_sources
    ON account_sales_sources (email) WHERE sales_source IS NULL;
CREATE TABLE IF NOT EXISTS google_sign_in_attempts (
    browser_token TEXT PRIMARY KEY NOT NULL,
    state TEXT NOT NULL,
    nonce TEXT NOT NULL,
    verifier TEXT NOT NULL,
    expires INTEGER NOT NULL
) STRICT;
CREATE TABLE IF NOT EXISTS sessions (
    digest BLOB PRIMARY KEY NOT NULL,
    email TEXT NOT NULL REFERENCES approved_google_accounts(email) ON DELETE CASCADE,
    expires INTEGER NOT NULL
) STRICT;`

// Store manages the operator allowlist and expiring browser credentials.
type Store struct{ db *sql.DB }

// Open creates or opens an owner-only access database at filename. The caller
// closes the returned store.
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
	var unrelated bool
	err = db.QueryRowContext(ctx, `
SELECT EXISTS (SELECT 1 FROM sqlite_schema WHERE type = 'table'
  AND name NOT IN ('approved_google_accounts', 'account_sales_sources', 'google_sign_in_attempts', 'sessions'))`).Scan(&unrelated)
	if err != nil {
		return nil, errors.Join(err, db.Close())
	}
	if unrelated {
		return nil, errors.Join(errors.New("use a separate access database, not the reporting database"), db.Close())
	}
	if _, err := db.ExecContext(ctx, schema); err != nil {
		return nil, errors.Join(err, db.Close())
	}
	return &Store{db: db}, nil
}

// Close releases the access database connections.
func (s *Store) Close() error { return s.db.Close() }

// SetApproval grants or revokes access for an exact Google sign-in address.
// A supplied subject binds a manually confirmed account. Revocation deletes
// every session issued under that approval.
func (s *Store) SetApproval(ctx context.Context, email, subject string, approved bool) error {
	email = strings.ToLower(strings.TrimSpace(email))
	address, err := mail.ParseAddress(email)
	if err != nil || address.Address != email || address.Name != "" {
		return errors.New("provide a single Google sign-in email address")
	}
	if approved {
		result, err := s.db.ExecContext(ctx, `
INSERT INTO approved_google_accounts(email, subject) VALUES (?, NULLIF(?, ''))
ON CONFLICT(email) DO UPDATE SET subject = COALESCE(approved_google_accounts.subject, excluded.subject)
WHERE approved_google_accounts.subject IS NULL OR excluded.subject IS NULL
   OR approved_google_accounts.subject = excluded.subject`, email, subject)
		if err != nil {
			return err
		}
		if count, err := result.RowsAffected(); err != nil || count > 0 {
			return err
		}
		return fmt.Errorf("%s is already bound to a different Google account; revoke it before replacing it", email)
	} else {
		_, err = s.db.ExecContext(ctx, `DELETE FROM approved_google_accounts WHERE email = ?`, email)
	}
	return err
}

// Attempt stores the values needed to correlate and verify a single OAuth callback.
type Attempt struct {
	State, Nonce, Verifier string
}

// StartAttempt saves an expiring attempt and returns its opaque browser token.
func (s *Store) StartAttempt(ctx context.Context, attempt Attempt, expires time.Time) (string, error) {
	token := rand.Text()
	if _, err := s.db.ExecContext(ctx, `DELETE FROM google_sign_in_attempts WHERE expires <= ?`, time.Now().Unix()); err != nil {
		return "", err
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO google_sign_in_attempts VALUES (?, ?, ?, ?, ?)`,
		token, attempt.State, attempt.Nonce, attempt.Verifier, expires.Unix())
	return token, err
}

// TakeAttempt atomically consumes a matching unexpired attempt, or returns
// sql.ErrNoRows if the browser token or state is invalid.
func (s *Store) TakeAttempt(ctx context.Context, token, state string) (Attempt, error) {
	var attempt Attempt
	err := s.db.QueryRowContext(ctx, `
DELETE FROM google_sign_in_attempts WHERE browser_token = ? AND state = ? AND expires > ?
RETURNING state, nonce, verifier`, token, state, time.Now().Unix()).
		Scan(&attempt.State, &attempt.Nonce, &attempt.Verifier)
	return attempt, err
}

// CreateSession returns a committed session token for an approved Google subject. When
// authoritativeEmail is true, Google can bind a preapproved email at first sign-in.
// An unapproved or mismatched identity returns sql.ErrNoRows after a successful rollback.
func (s *Store) CreateSession(ctx context.Context, email, subject string, authoritativeEmail bool, expires time.Time) (token string, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer func() { err = rollbackAccessTx(tx, err) }()

	var approvedEmail string
	err = tx.QueryRowContext(ctx, `
UPDATE approved_google_accounts SET subject = ?
WHERE email = ? AND (subject = ? OR (subject IS NULL AND ?))
  AND NOT EXISTS (SELECT 1 FROM approved_google_accounts WHERE subject = ? AND email <> ?)
RETURNING email`, subject, strings.ToLower(email), subject, authoritativeEmail, subject, strings.ToLower(email)).Scan(&approvedEmail)
	if err != nil {
		return "", err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE expires <= ?`, time.Now().Unix()); err != nil {
		return "", err
	}
	token = rand.Text()
	digest := sha256.Sum256([]byte(token))
	if _, err := tx.ExecContext(ctx, `INSERT INTO sessions VALUES (?, ?, ?)`, digest[:], approvedEmail, expires.Unix()); err != nil {
		return "", err
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	return token, nil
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

// EndSession invalidates the session identified by token.
func (s *Store) EndSession(ctx context.Context, token string) error {
	digest := sha256.Sum256([]byte(token))
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE digest = ?`, digest[:])
	return err
}
