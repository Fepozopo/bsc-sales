package web

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"os"
	"slices"
	"strconv"
	"time"

	"github.com/Fepozopo/bsc-sales/internal/access"
	"github.com/Fepozopo/bsc-sales/internal/hotsheet"
	"github.com/Fepozopo/bsc-sales/internal/salesdb"
)

const (
	hotSheetDownloadRoute = "GET /hot-sheet/download"
	hotSheetRequestLimit  = 4 // One active download and up to three waiting.
	hotSheetWaitLimit     = 20 * time.Second
)

// hotSheetSources maps each reportable Hot Sheet product line to the account
// sales-source grant required to download it. NON is intentionally unmapped.
var hotSheetSources = map[string]string{
	"2021": "21", "ASC": "ASC", "BJP": "BJP", "BAS": "BSC",
	"GTG": "GTG", "OAT": "OAT", "SMD": "SM",
}

// canViewInventory checks the account grant for a product line on item pages
// and the Hot Sheet. URL report filters never grant inventory access.
func canViewInventory(scope access.SalesScope, productLine string) bool {
	source, mapped := hotSheetSources[productLine]
	return mapped && (scope.All || slices.Contains(scope.Sources, source))
}

// hotSheetPage describes the snapshot and product lines available to the account.
type hotSheetPage struct {
	Header         headerData
	HasGrant       bool
	SnapshotDate   string
	InvoiceThrough string
	ProductLines   []string
}

// hotSheet renders only product lines in the current snapshot and the current grant.
func (s site) hotSheet(w http.ResponseWriter, r *http.Request) {
	page := hotSheetPage{Header: pageHeader(r, "Hot Sheet", "hot-sheet", nil)}
	scope := reportAccount(r).Scope
	for line := range hotSheetSources {
		if canViewInventory(scope, line) {
			page.HasGrant = true
			break
		}
	}
	if !page.HasGrant {
		render(w, "hot-sheet.html", page)
		return
	}
	ctx := r.Context()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		serverError(w, "begin_hot_sheet_read", err)
		return
	}
	defer func() { _ = tx.Rollback() }()
	q := s.queries.WithTx(tx)
	snapshot, err := q.GetInventorySnapshot(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		render(w, "hot-sheet.html", page)
		return
	}
	if err != nil {
		serverError(w, "get_inventory_snapshot", err)
		return
	}
	page.SnapshotDate = snapshot.ReportDate
	invoiceThrough, err := confirmedInvoiceThrough(ctx, q)
	if err != nil {
		serverError(w, "get_invoice_coverage", err)
		return
	}
	if !invoiceThrough.IsZero() {
		page.InvoiceThrough = invoiceThrough.Format(time.DateOnly)
	}
	lines, err := q.ListInventoryProductLines(ctx)
	if err != nil {
		serverError(w, "list_inventory_product_lines", err)
		return
	}
	for _, line := range lines {
		if canViewInventory(scope, line) {
			page.ProductLines = append(page.ProductLines, line)
		}
	}
	render(w, "hot-sheet.html", page)
}

// downloadHotSheet rechecks the product-line grant, waits for the shared
// download slot, then sends a cached or freshly generated private attachment.
func (s site) downloadHotSheet(w http.ResponseWriter, r *http.Request) {
	lines := r.URL.Query()["product_line"]
	if len(lines) != 1 || !canViewInventory(reportAccount(r).Scope, lines[0]) {
		http.NotFound(w, r)
		return
	}

	select {
	case s.hotSheetRequests <- struct{}{}:
		defer func() { <-s.hotSheetRequests }()
	default:
		hotSheetBusy(w)
		return
	}

	ctx := r.Context()
	wait, cancel := context.WithTimeout(ctx, hotSheetWaitLimit)
	defer cancel()
	// Keep the slot until the workbook has been sent so slow downloads cannot
	// accumulate workbook buffers.
	select {
	case s.hotSheetDownloadSlot <- struct{}{}:
		defer func() { <-s.hotSheetDownloadSlot }()
	case <-wait.Done():
	}
	if wait.Err() != nil {
		if ctx.Err() == nil {
			hotSheetBusy(w)
		}
		return
	}
	cancel()

	line := lines[0]
	data, asOf, err := s.hotSheetWorkbook(w, ctx, line)
	if errors.Is(err, sql.ErrNoRows) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		serverError(w, "prepare_hot_sheet_workbook", err)
		return
	}
	filename := line + "_hotsheet_" + asOf.Format("20060102") + ".xlsx"
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Type", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": filename}))
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	if r.Method != http.MethodHead {
		_, _ = w.Write(data)
	}
}

// hotSheetBusy tells the client to retry when no download slot is available.
func hotSheetBusy(w http.ResponseWriter) {
	const retryAfterSeconds = "5"
	w.Header().Set("Retry-After", retryAfterSeconds)
	http.Error(w, "Hot Sheet downloads are busy. Please try again in a few seconds.", http.StatusServiceUnavailable)
}

// hotSheetWorkbook returns a workbook and its inventory date. Cache lookup and
// input loading use the same SQLite snapshot so imports cannot mix revisions.
func (s site) hotSheetWorkbook(w http.ResponseWriter, ctx context.Context, line string) ([]byte, time.Time, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, time.Time{}, err
	}
	defer func() { _ = tx.Rollback() }()
	q := s.queries.WithTx(tx)
	snapshot, err := q.GetInventorySnapshot(ctx)
	if err != nil {
		return nil, time.Time{}, err
	}
	asOf, err := time.Parse(time.DateOnly, snapshot.ReportDate)
	if err != nil {
		return nil, time.Time{}, err
	}
	var cachePath string
	if s.hotSheetCache.Directory != "" {
		revision, err := q.GetHotSheetInvoiceRevision(ctx)
		if err != nil {
			return nil, time.Time{}, err
		}
		cachePath, err = s.hotSheetCache.path(line, snapshot, revision)
		if err != nil {
			recordRequestError(w, "open_hot_sheet_cache", err)
		} else if data, err := os.ReadFile(cachePath); err == nil {
			return data, asOf, tx.Commit()
		} else if !errors.Is(err, os.ErrNotExist) {
			recordRequestError(w, "read_hot_sheet_cache", err)
		}
	}
	input, err := hotSheetInput(ctx, q, line, asOf)
	if err != nil {
		return nil, time.Time{}, err
	}
	// Formatting can be slow; release the read snapshot before building Excel.
	if err := tx.Commit(); err != nil {
		return nil, time.Time{}, err
	}
	workbook, err := hotsheet.Workbook(ctx, input)
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("build Hot Sheet: %w", err)
	}
	data := workbook.Bytes()
	if cachePath != "" {
		if err := saveHotSheetCache(cachePath, line, data); err != nil {
			recordRequestError(w, "save_hot_sheet_cache", err)
		}
	}
	return data, asOf, nil
}

// hotSheetInput returns inventory and aggregate demand for line in q's snapshot.
// Demand uses the earlier of the inventory and confirmed invoice dates, or the
// inventory date alone if invoice coverage is not yet confirmed.
func hotSheetInput(ctx context.Context, q *salesdb.Queries, line string, asOf time.Time) (hotsheet.Input, error) {
	input := hotsheet.Input{AsOf: asOf}
	var err error
	input.Items, err = q.ListInventoryItems(ctx, line)
	if err != nil {
		return input, err
	}
	if len(input.Items) == 0 {
		return input, sql.ErrNoRows
	}
	invoiceThrough, err := confirmedInvoiceThrough(ctx, q)
	if err != nil {
		return input, err
	}
	input.DemandThrough = input.AsOf
	if !invoiceThrough.IsZero() && invoiceThrough.Before(input.AsOf) {
		input.DemandThrough = invoiceThrough
	}
	first, before := hotsheet.InvoiceMonths(input.DemandThrough)
	if first.Before(before) {
		input.Demand, err = q.ListMonthlyInventoryDemand(ctx, salesdb.ListMonthlyInventoryDemandParams{
			ProductLine: line, DateFrom: first.Format(time.DateOnly), DateBefore: before.Format(time.DateOnly),
		})
		if err != nil {
			return input, err
		}
	}
	return input, nil
}
