// Command manage-access manages Cloudflare account approvals and sales-source grants.
package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"strings"

	"github.com/Fepozopo/bsc-sales/internal/access"
)

// main validates flags and runs the requested access administration command.
func main() {
	database := flag.String("access-db", "", "path to the server's separate access database")
	subject := flag.String("cloudflare-subject", "", "optionally bind a verified Cloudflare subject at approval time")
	var scope access.SalesScope
	flag.BoolVar(&scope.All, "all-sources", false, "grant all reportable sources, for set-sources only")
	flag.Func("source", "grant an exact source code; repeat as needed or use -source= for (Blank)", func(code string) error {
		scope.Sources = append(scope.Sources, code)
		return nil
	})
	flag.Usage = func() {
		if _, err := fmt.Fprintln(flag.CommandLine.Output(), `Usage:
  manage-access -access-db PATH list
  manage-access -access-db PATH [-cloudflare-subject SUBJECT] approve EMAIL
  manage-access -access-db PATH revoke EMAIL
  manage-access -access-db PATH [-all-sources | -source CODE ...] set-sources EMAIL
  Use set-sources without grant flags to clear the account's sources.`); err != nil {
			log.Fatalf("write manage-access usage: %v", err)
		}
		flag.PrintDefaults()
	}
	flag.Parse()
	action, email := flag.Arg(0), flag.Arg(1)
	validAction := (action == "list" && flag.NArg() == 1) ||
		((action == "approve" || action == "revoke" || action == "set-sources") && flag.NArg() == 2)
	hasScope := scope.All || len(scope.Sources) > 0
	if *database == "" || !validAction || (action != "approve" && *subject != "") ||
		strings.TrimSpace(*subject) != *subject || (action != "set-sources" && hasScope) ||
		(scope.All && len(scope.Sources) > 0) {
		flag.Usage()
		os.Exit(2)
	}
	if err := run(*database, action, email, *subject, scope); err != nil {
		log.Fatal(err)
	}
}

// run lists approvals with grants or applies one access change to the database.
func run(database, action, email, subject string, scope access.SalesScope) (err error) {
	ctx := context.Background()
	store, err := access.Open(ctx, database)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, store.Close()) }()

	switch action {
	case "list":
		accounts, err := store.ListAccounts(ctx)
		if err != nil {
			return err
		}
		for _, account := range accounts {
			status := "bound"
			if account.Pending {
				status = "pending"
			}
			fmt.Printf("%s\t%s\t%s\n", account.Email, status, describeScope(account.Scope))
		}
		return nil
	case "set-sources":
		if err := store.SetSalesScope(ctx, email, scope); errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("no approval for %s", email)
		} else if err != nil {
			return err
		}
	case "approve", "revoke":
		if err := store.SetApproval(ctx, email, subject, action == "approve"); err != nil {
			return err
		}
	default:
		return fmt.Errorf("unknown access command %q", action)
	}
	fmt.Printf("%s: %s\n", action, email)
	return nil
}

// describeScope formats the grant, distinguishing (Blank) from an empty grant.
func describeScope(scope access.SalesScope) string {
	if scope.All {
		return "all sources"
	}
	if len(scope.Sources) == 0 {
		return "no sources"
	}
	codes := make([]string, 0, len(scope.Sources))
	for _, code := range scope.Sources {
		if code == "" {
			codes = append(codes, "(Blank)")
		} else {
			codes = append(codes, fmt.Sprintf("%q", code))
		}
	}
	return strings.Join(codes, ", ")
}
