// Command import-salespeople loads names from an ERP directory into a private SQLite database.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
)

// main runs the command and returns its exit status to the shell.
func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	status := run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr)
	stop()
	os.Exit(status)
}

// run reports a read-only preview by default and writes only after confirmation
// in commit mode. Usage and operational errors return status 2.
func run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("import-salespeople", flag.ContinueOnError)
	flags.SetOutput(stderr)
	database := flags.String("database", "", "existing migrated private SQLite database")
	commit := flags.Bool("commit", false, "prompt before applying the preview")
	flags.Usage = func() {
		_, _ = fmt.Fprintln(stderr, "Usage: import-salespeople -database history.sqlite [-commit] salespersons.csv")
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}
	if *database == "" || flags.NArg() != 1 {
		flags.Usage()
		return 2
	}

	names, stats, err := readDirectory(flags.Arg(0))
	if err == nil {
		stats, err = applyDirectory(ctx, *database, names, stats, false)
	}
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 2
	}
	if *commit && stats.Inserted+stats.Filled+stats.Renamed > 0 {
		if err := writeReport(stderr, stats); err != nil {
			return 2
		}
		if _, err := fmt.Fprint(stderr, "Type commit to write these names to the specified database: "); err != nil {
			return 2
		}
		scanner := bufio.NewScanner(stdin)
		if scanner.Scan() && strings.TrimSpace(scanner.Text()) == "commit" {
			stats, err = applyDirectory(ctx, *database, names, stats, true)
		} else {
			err = scanner.Err()
		}
		if err != nil {
			_, _ = fmt.Fprintln(stderr, err)
			return 2
		}
	}
	if err := writeReport(stdout, stats); err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 2
	}
	return 0
}

// writeReport writes aggregate counts without exposing salesperson codes or names.
func writeReport(w io.Writer, stats report) error {
	encoder := json.NewEncoder(w)
	encoder.SetIndent("", "  ")
	return encoder.Encode(stats)
}
