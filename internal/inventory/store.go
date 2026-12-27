package inventory

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Fepozopo/bsc-sales/internal/salesdb"
)

// Preview reports only snapshot metadata and counts, omitting inventory data.
type Preview struct {
	ReportDate         string         `json:"report_date"`
	CurrentReportDate  string         `json:"current_report_date,omitempty"`
	Filename           string         `json:"filename"`
	ItemsByProductLine map[string]int `json:"items_by_product_line"`
	Items              int            `json:"items"`
	Added              int            `json:"added"`
	Removed            int            `json:"removed"`
	Committed          bool           `json:"committed"`
}

// Refresh previews a validated snapshot against the private database, and asks
// confirm (if supplied) before atomically replacing it. If the saved snapshot
// changes while the operator considers the preview, the operator must retry.
func Refresh(ctx context.Context, path string, snapshot Snapshot, confirm func(Preview) bool) (Preview, error) {
	preview := Preview{ReportDate: snapshot.ReportDate, Filename: snapshot.Filename, Items: len(snapshot.Items),
		ItemsByProductLine: make(map[string]int)}
	if preview.Items == 0 || snapshot.ReportDate == "" {
		return preview, errors.New("a validated nonempty inventory snapshot is required")
	}
	for _, item := range snapshot.Items {
		preview.ItemsByProductLine[item.ProductLine]++
	}
	current, err := previewRefresh(ctx, path, snapshot, &preview)
	if err != nil || confirm == nil || !confirm(preview) {
		return preview, err
	}

	db, err := openDatabase(path, true)
	if err != nil {
		return preview, err
	}
	defer func() { _ = db.Close() }()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return preview, err
	}
	defer func() { _ = tx.Rollback() }()
	latest, err := currentSnapshot(ctx, tx)
	if err != nil {
		return preview, err
	}
	if latest != current {
		return preview, errors.New("inventory snapshot changed after preview; run the refresh again")
	}
	if err := replace(ctx, tx, snapshot, preview); err != nil {
		return preview, err
	}
	if err := tx.Commit(); err != nil {
		return preview, err
	}
	preview.Committed = true
	return preview, nil
}

// openDatabase opens an existing owner-only database. Writers acquire the
// write lock at BEGIN so the post-confirmation check and replacement are atomic.
func openDatabase(path string, write bool) (*sql.DB, error) {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		return nil, errors.New("database must exist and be a private file (owner access only)")
	}
	path, err = filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	mode := "mode=ro&_pragma=busy_timeout(5000)"
	if write {
		mode = "mode=rw&_txlock=immediate&_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)"
	}
	dsn := url.URL{Scheme: "file", Path: path, RawQuery: mode}
	return sql.Open("sqlite", dsn.String())
}

// previewRefresh calculates SKU additions and removals from a coherent read-only
// view and rejects a report dated earlier than the currently published snapshot.
func previewRefresh(ctx context.Context, path string, snapshot Snapshot, preview *Preview) (salesdb.InventorySnapshot, error) {
	var current salesdb.InventorySnapshot
	db, err := openDatabase(path, false)
	if err != nil {
		return current, err
	}
	defer func() { _ = db.Close() }()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return current, err
	}
	defer func() { _ = tx.Rollback() }()
	current, err = currentSnapshot(ctx, tx)
	if err != nil {
		return current, err
	}
	preview.CurrentReportDate = current.ReportDate
	if snapshot.ReportDate < current.ReportDate {
		return current, fmt.Errorf("report date %s is older than the current snapshot (%s)", snapshot.ReportDate, current.ReportDate)
	}
	rows, err := tx.QueryContext(ctx, `SELECT sku FROM sku_inventory`)
	if err != nil {
		return current, err
	}
	defer func() { _ = rows.Close() }()
	incoming := make(map[string]bool, len(snapshot.Items))
	for _, item := range snapshot.Items {
		incoming[strings.ToUpper(item.Sku)] = true
	}
	for rows.Next() {
		var sku string
		if err := rows.Scan(&sku); err != nil {
			return current, err
		}
		key := strings.ToUpper(sku)
		if incoming[key] {
			delete(incoming, key)
		} else {
			preview.Removed++
		}
	}
	preview.Added = len(incoming)
	return current, rows.Err()
}

// currentSnapshot returns zero metadata before the first successful import.
func currentSnapshot(ctx context.Context, tx *sql.Tx) (salesdb.InventorySnapshot, error) {
	snapshot, err := salesdb.New(tx).GetInventorySnapshot(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return snapshot, err
}

// replace writes all items and their metadata under the caller's write lock.
func replace(ctx context.Context, tx *sql.Tx, snapshot Snapshot, preview Preview) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM sku_inventory`); err != nil {
		return err
	}
	insert, err := tx.PrepareContext(ctx, `INSERT INTO sku_inventory (
		sku, product_line, class_description, status, description, occasion, upc, foil, card_size, royalty_code, inactive,
		on_hand, on_po, on_sales_order, on_backorder, sold_ytd, issued_ytd, sales_ytd, sold_py, issued_py, sales_py
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return err
	}
	defer func() { _ = insert.Close() }()
	for _, item := range snapshot.Items {
		if _, err := insert.ExecContext(ctx, item.Sku, item.ProductLine, item.ClassDescription, item.Status, item.Description,
			item.Occasion, item.Upc, item.Foil, item.CardSize, item.RoyaltyCode, item.Inactive, item.OnHand, item.OnPo,
			item.OnSalesOrder, item.OnBackorder, item.SoldYtd, item.IssuedYtd, item.SalesYtd, item.SoldPy, item.IssuedPy, item.SalesPy); err != nil {
			return fmt.Errorf("write inventory item: %w", err)
		}
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO inventory_snapshot (id, report_date, imported_at, filename, item_count, product_line_count)
		VALUES (1, ?, ?, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET report_date = excluded.report_date, imported_at = excluded.imported_at,
			filename = excluded.filename, item_count = excluded.item_count, product_line_count = excluded.product_line_count`,
		snapshot.ReportDate, time.Now().UTC().Format(time.RFC3339Nano), snapshot.Filename, preview.Items, len(preview.ItemsByProductLine))
	return err
}
