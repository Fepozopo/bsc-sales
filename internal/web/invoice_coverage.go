package web

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/Fepozopo/bsc-sales/internal/salesdb"
)

// confirmedInvoiceThrough reads the last covered invoice day from the caller's
// reporting snapshot. A zero date means no import has confirmed coverage yet.
func confirmedInvoiceThrough(ctx context.Context, queries *salesdb.Queries) (time.Time, error) {
	date, err := queries.GetInvoiceCoverage(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, err
	}
	return time.Parse(time.DateOnly, date)
}
