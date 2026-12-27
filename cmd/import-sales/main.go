// Command import-sales validates ERP workbooks and optionally commits them to a private database.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strconv"
	"strings"

	"github.com/Fepozopo/bsc-sales/internal/importer"
)

// main runs the CLI and propagates its validation or operational exit status.
func main() {
	os.Exit(run())
}

// run parses local input, reports usage or writes a redacted JSON report, and
// returns an exit code.
func run() int {
	o := importer.Options{ValueColumns: make(map[string]int)}
	var commit bool
	flag.Usage = func() {
		if _, err := fmt.Fprintln(flag.CommandLine.Output(), "Usage: import-sales [options] incoming.xlsx [more.xlsx ...]"); err != nil {
			log.Printf("write import usage: %v", err)
			return
		}
		flag.PrintDefaults()
	}
	flag.StringVar(&o.TempDir, "temp-dir", "", "parent directory for private scratch files (default: system temp)")
	flag.StringVar(&o.Target.Path, "database", "", "migrated private SQLite database for overlap checks")
	flag.BoolVar(&commit, "commit", false, "after the dry run, prompt before inserting into -database")
	flag.Func("complete-through", "confirm invoice data is complete through this date (YYYY-MM-DD)", func(value string) error {
		if value == "" {
			return fmt.Errorf("expected YYYY-MM-DD")
		}
		o.Target.CompleteThrough = value
		return nil
	})
	flag.BoolVar(&o.Target.NoCoverageChange, "no-coverage-change", false, "commit without confirming a new invoice coverage date")
	flag.IntVar(&o.QuantityScale, "quantity-scale", importer.QuantityScale, "stored decimal places for shipped quantities")
	flag.IntVar(&o.PriceScale, "price-scale", importer.PriceScale, "stored decimal places for unit prices")
	flag.IntVar(&o.AmountScale, "amount-scale", importer.AmountScale, "stored decimal places for extension amounts")
	flag.Func("baseline", "existing-invoice workbook for comparison (repeatable)", func(path string) error {
		o.Baseline = append(o.Baseline, path)
		return nil
	})
	flag.Func("map", "incoming mapping override Field=Column (one-based value column; repeatable)", func(value string) error {
		field, raw, _ := strings.Cut(value, "=")
		column, err := strconv.Atoi(raw)
		if field == "" || err != nil {
			return fmt.Errorf("expected Field=Column")
		}
		o.ValueColumns[field] = column
		return nil
	})
	flag.Parse()
	if flag.NArg() == 0 {
		flag.Usage()
		return 2
	}
	if commit {
		o.Target.Confirm = confirm
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	report, err := importer.Run(ctx, flag.Args(), o)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(report); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	if report.Blocked() {
		return 1
	}
	return 0
}

// confirm displays the validated preview and accepts only the explicit word commit.
func confirm(report importer.Report) bool {
	preview := json.NewEncoder(os.Stderr)
	preview.SetIndent("", "  ")
	if err := preview.Encode(report); err != nil {
		return false
	}
	fmt.Fprint(os.Stderr, "Type commit to write this batch to the specified database: ")
	scanner := bufio.NewScanner(os.Stdin)
	return scanner.Scan() && strings.TrimSpace(scanner.Text()) == "commit"
}
