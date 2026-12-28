package access

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// TestOpenMigratesCloudflareApprovals verifies old bindings and grants survive
// the upgrade and that enrollment and revocation work after reopening.
func TestOpenMigratesCloudflareApprovals(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "access.sqlite")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	legacy, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	// Use the previous on-disk layout independently of the current schema.
	_, err = legacy.ExecContext(ctx, `
CREATE TABLE approved_cloudflare_accounts (
    email TEXT PRIMARY KEY NOT NULL,
    subject TEXT NOT NULL UNIQUE CHECK (subject <> '')
) STRICT;
CREATE TABLE account_sales_sources (
    email TEXT NOT NULL REFERENCES approved_cloudflare_accounts(email) ON DELETE CASCADE,
    sales_source TEXT,
    UNIQUE (email, sales_source)
) STRICT;
CREATE UNIQUE INDEX account_all_sales_sources
    ON account_sales_sources (email) WHERE sales_source IS NULL;
INSERT INTO approved_cloudflare_accounts VALUES
    ('all@example.com', 'all-subject'), ('limited@example.com', 'limited-subject');
INSERT INTO account_sales_sources VALUES
    ('all@example.com', NULL), ('limited@example.com', ''), ('limited@example.com', 'BSC');
`)
	if err := errors.Join(err, legacy.Close()); err != nil {
		t.Fatal(err)
	}

	for range 2 {
		store, err := Open(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		accounts, listErr := store.ListAccounts(ctx)
		if err := errors.Join(listErr, store.Close()); err != nil {
			t.Fatal(err)
		}
		want := []Account{
			{Email: "all@example.com", Scope: SalesScope{All: true}},
			{Email: "limited@example.com", Scope: SalesScope{Sources: []string{"", "BSC"}}},
		}
		if !reflect.DeepEqual(accounts, want) {
			t.Fatalf("migrated accounts = %+v, want %+v", accounts, want)
		}
	}

	store, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if _, err := store.ApprovedAccount(ctx, "limited@example.com", "limited-subject"); err != nil {
		t.Fatalf("original binding rejected: %v", err)
	}
	if _, err := store.ApprovedAccount(ctx, "limited@example.com", "new-subject"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("changed subject: got %v, want sql.ErrNoRows", err)
	}
	if err := store.SetApproval(ctx, "limited@example.com", "", false); err != nil {
		t.Fatal(err)
	}
	if err := store.SetApproval(ctx, "limited@example.com", "", true); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ApprovedAccount(ctx, "limited@example.com", "all-subject"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("subject already bound to another email: got %v, want sql.ErrNoRows", err)
	}
	account, err := store.ApprovedAccount(ctx, "limited@example.com", "new-subject")
	want := Account{Email: "limited@example.com"}
	if err != nil || !reflect.DeepEqual(account, want) {
		t.Fatalf("re-enrolled account = %+v, err = %v; want %+v without old grants", account, err, want)
	}
}
