// Command import-dry-run validates ERP workbooks without opening a reporting database.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"strings"

	"github.com/Fepozopo/bsc-sales/internal/importdryrun"
)

// main runs the CLI and propagates its validation or operational exit status.
func main() {
	os.Exit(run())
}

// run parses local input, writes the redacted report as JSON and returns an exit code.
func run() int {
	o := importdryrun.Options{ValueColumns: make(map[string]int)}
	flag.Usage = func() {
		fmt.Fprintln(flag.CommandLine.Output(), "Usage: import-dry-run [options] incoming.xlsx [more.xlsx ...]")
		flag.PrintDefaults()
	}
	flag.StringVar(&o.TempDir, "temp-dir", "", "parent directory for private scratch files (default: system temp)")
	flag.IntVar(&o.QuantityScale, "quantity-scale", 3, "stored decimal places for shipped quantities")
	flag.IntVar(&o.PriceScale, "price-scale", 3, "stored decimal places for unit prices")
	flag.IntVar(&o.AmountScale, "amount-scale", 2, "stored decimal places for extension amounts")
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
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	report, err := importdryrun.Run(ctx, flag.Args(), o)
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
