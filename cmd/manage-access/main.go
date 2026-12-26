// Command manage-access approves or revokes Google accounts for BSC Sales Explorer.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"strings"

	"github.com/Fepozopo/bsc-sales/internal/access"
)

// main validates flags and applies an operator's approval or revocation.
func main() {
	database := flag.String("access-db", "", "path to the server's separate access database")
	subject := flag.String("google-account-id", "", "Google account ID confirmed through a work channel, for approval only")
	flag.Usage = func() {
		fmt.Fprintln(flag.CommandLine.Output(), "Usage: manage-access -access-db PATH [-google-account-id ID] {approve|revoke} EMAIL")
		flag.PrintDefaults()
	}
	flag.Parse()
	action, email := flag.Arg(0), flag.Arg(1)
	if *database == "" || flag.NArg() != 2 || (action != "approve" && action != "revoke") ||
		(action == "revoke" && *subject != "") || strings.TrimSpace(*subject) != *subject {
		flag.Usage()
		os.Exit(2)
	}
	if err := updateAccess(*database, email, *subject, action == "approve"); err != nil {
		log.Fatal(err)
	}
	fmt.Printf("%s: %s\n", action, email)
}

// updateAccess applies one approval change to database and closes the store.
func updateAccess(database, email, subject string, approved bool) error {
	ctx := context.Background()
	store, err := access.Open(ctx, database)
	if err != nil {
		return err
	}
	return errors.Join(store.SetApproval(ctx, email, subject, approved), store.Close())
}
