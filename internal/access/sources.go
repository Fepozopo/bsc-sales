package access

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// SalesScope grants either all reportable sources or the exact source codes
// listed in Sources. An empty list grants nothing; a code of "" grants (Blank).
type SalesScope struct {
	All     bool
	Sources []string
}

// Account holds an approved sign-in address and its current reporting grant.
type Account struct {
	Email string
	Scope SalesScope
}

// accountColumns reads the approval and all of its grants in one SQLite snapshot.
const accountColumns = `SELECT a.email, (
    SELECT json_group_array(sales_source ORDER BY sales_source)
    FROM account_sales_sources WHERE email = a.email
) FROM approved_google_accounts a`

// ListAccounts returns approved accounts and their grants in email order,
// reporting errors from reading or closing the result set.
func (s *Store) ListAccounts(ctx context.Context) (accounts []Account, err error) {
	rows, err := s.db.QueryContext(ctx, accountColumns+` ORDER BY a.email`)
	if err != nil {
		return nil, err
	}
	defer func() {
		if closeErr := rows.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("close account query rows: %w", closeErr))
		}
	}()

	for rows.Next() {
		account, err := scanAccount(rows)
		if err != nil {
			return nil, err
		}
		accounts = append(accounts, account)
	}
	return accounts, rows.Err()
}

// SessionAccount returns the current approval and grant behind an unexpired
// session, or sql.ErrNoRows. Grant changes take effect on the next request.
func (s *Store) SessionAccount(ctx context.Context, token string) (Account, error) {
	digest := sha256.Sum256([]byte(token))
	return scanAccount(s.db.QueryRowContext(ctx, accountColumns+`
JOIN sessions ON sessions.email = a.email
WHERE sessions.digest = ? AND sessions.expires > ?`, digest[:], time.Now().Unix()))
}

// accountScanner is the Scan operation shared by database/sql rows and row.
type accountScanner interface{ Scan(...any) error }

// scanAccount decodes the grant array, where SQL NULL represents all sources.
func scanAccount(row accountScanner) (Account, error) {
	var account Account
	var encoded string
	if err := row.Scan(&account.Email, &encoded); err != nil {
		return Account{}, err
	}
	var sources []*string
	if err := json.Unmarshal([]byte(encoded), &sources); err != nil {
		return Account{}, err
	}
	for _, source := range sources {
		if source == nil {
			account.Scope.All = true
		} else {
			account.Scope.Sources = append(account.Scope.Sources, *source)
		}
	}
	return account, nil
}

// SetSalesScope replaces the grant for an approved email atomically. It returns
// sql.ErrNoRows if the approval does not exist and the transaction rolls back.
func (s *Store) SetSalesScope(ctx context.Context, email string, scope SalesScope) (err error) {
	if scope.All && len(scope.Sources) > 0 {
		return errors.New("choose all sources or specific source codes")
	}
	codes := slices.Clone(scope.Sources)
	for _, code := range codes {
		if code != strings.TrimSpace(code) {
			return errors.New("source codes cannot have leading or trailing whitespace")
		}
	}
	slices.Sort(codes)
	codes = slices.Compact(codes)

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { err = rollbackAccessTx(tx, err) }()

	var approvedEmail string
	if err := tx.QueryRowContext(ctx, `SELECT email FROM approved_google_accounts WHERE email = ?`,
		strings.ToLower(strings.TrimSpace(email))).Scan(&approvedEmail); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM account_sales_sources WHERE email = ?`, approvedEmail); err != nil {
		return err
	}
	if scope.All {
		if _, err := tx.ExecContext(ctx, `INSERT INTO account_sales_sources (email) VALUES (?)`, approvedEmail); err != nil {
			return err
		}
	}
	for _, code := range codes {
		if _, err := tx.ExecContext(ctx, `INSERT INTO account_sales_sources (email, sales_source) VALUES (?, ?)`, approvedEmail, code); err != nil {
			return err
		}
	}
	return tx.Commit()
}
