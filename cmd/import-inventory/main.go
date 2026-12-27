// Command import-inventory previews or explicitly replaces the private Sage snapshot.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"

	"github.com/Fepozopo/bsc-sales/internal/inventory"
)

// main runs the operator command and propagates its exit status.
func main() {
	os.Exit(run())
}

// run validates the workbook and prints aggregate preview or commit results.
func run() int {
	database := flag.String("database", "", "migrated private SQLite database")
	commit := flag.Bool("commit", false, "preview and prompt before replacing the snapshot")
	flag.Parse()
	if flag.NArg() != 1 || *database == "" {
		fmt.Fprintln(os.Stderr, "Usage: import-inventory -database private.sqlite [-commit] inventory.xlsx")
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	snapshot, err := inventory.Read(ctx, flag.Arg(0))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	var approve func(inventory.Preview) bool
	if *commit {
		approve = confirm
	}
	preview, err := inventory.Refresh(ctx, *database, snapshot, approve)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	output := json.NewEncoder(os.Stdout)
	output.SetIndent("", "  ")
	if err := output.Encode(preview); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

// confirm displays the exact snapshot comparison and accepts only the word commit.
func confirm(preview inventory.Preview) bool {
	output := json.NewEncoder(os.Stderr)
	output.SetIndent("", "  ")
	if err := output.Encode(preview); err != nil {
		return false
	}
	fmt.Fprint(os.Stderr, "Type commit to replace the inventory snapshot: ")
	scanner := bufio.NewScanner(os.Stdin)
	return scanner.Scan() && strings.TrimSpace(scanner.Text()) == "commit"
}
