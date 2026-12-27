package inventory

import (
	"database/sql"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/Fepozopo/bsc-sales/internal/salesdb"
	"github.com/xuri/excelize/v2"
)

// sageFixture creates a labeled worksheet with exact decimals and textual identifiers.
func sageFixture(t *testing.T, date string, skus ...string) string {
	t.Helper()
	book := excelize.NewFile()
	defer func() { _ = book.Close() }()
	data := []any{"Product Line:", "BAS", "Class Description:", "Card", "Status:", "",
		"Quantity on Hand:", "4.125", "Quantity on Purchase Order:", "3", "Quantity on Sales Order:", "2", "Quantity on Back Order:", "1",
		"Total Quantity Available:", "4.125", "Quantity Sold YTD:", "0", "Quantity Issued YTD:", "0",
		"Quantity Sold PY:", "0", "Quantity Issued PY:", "0", "Foil:", "", "Occasion:", "BIRTHDAY", "Description:", "Card",
		"UPC:", "00100234", "Royalty Code:", "", "Dollars Sold YTD:", "1.20", "Dollars Sold PY:", "2.35", "Card Size:", "", "Inactive Item:", "No"}
	rows := [][]any{{"Example company", "Field metadata"}}
	for _, sku := range skus {
		rows = append(rows, []any{"Item Code:", sku}, nil, data)
	}
	rows = append(rows, []any{"Run Date:", date, "Page:", 1, "I/M Date:", date})
	for index, row := range rows {
		cell, _ := excelize.CoordinatesToCellName(1, index+1)
		if err := book.SetSheetRow("Sheet1", cell, &row); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(t.TempDir(), "inventory.xlsx")
	if err := book.SaveAs(path); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestSnapshotReplacement verifies validation and an actual mid-write failure
// cannot expose a partial refresh or remove the last good SKU.
func TestSnapshotReplacement(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "reports.sqlite")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.CommandContext(ctx, "goose", "-dir", "../../db/migrations", "-env=none", "sqlite3", path, "up").CombinedOutput(); err != nil {
		t.Fatalf("migrate: %v: %s", err, out)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	read := func(date string, skus ...string) Snapshot {
		t.Helper()
		snapshot, err := Read(ctx, sageFixture(t, date, skus...))
		if err != nil {
			t.Fatal(err)
		}
		return snapshot
	}
	approve := func(Preview) bool { return true }
	first := read("2026-12-24", "0001")
	if p, err := Refresh(ctx, path, first, approve); err != nil || !p.Committed || p.Added != 1 {
		t.Fatalf("initial refresh: %+v, %v", p, err)
	}
	if _, err := Read(ctx, sageFixture(t, "2026-12-25", "A", "a")); err == nil {
		t.Fatal("accepted a duplicate SKU")
	}
	if _, err := Read(ctx, sageFixture(t, "2026-12-25")); err == nil {
		t.Fatal("accepted an empty report")
	}
	if _, err := Refresh(ctx, path, read("2026-12-23", "OLD"), approve); err == nil {
		t.Fatal("accepted an older report")
	}

	if _, err := db.Exec(`CREATE TRIGGER reject_incoming BEFORE INSERT ON sku_inventory
		WHEN new.sku = 'BAD' BEGIN SELECT raise(ABORT, 'test write failure'); END`); err != nil {
		t.Fatal(err)
	}
	next := read("2026-12-25", "NEW", "BAD")
	if p, err := Refresh(ctx, path, next, approve); err == nil || p.Committed || p.Added != 2 || p.Removed != 1 {
		t.Fatalf("failed refresh: %+v, %v", p, err)
	}
	q := salesdb.New(db)
	items, err := q.ListInventoryItems(ctx, "BAS")
	if err != nil || len(items) != 1 || items[0].Sku != "0001" || items[0].Upc != "00100234" ||
		items[0].OnHand != 4125 || items[0].SalesYtd != 120 || items[0].SalesPy != 235 {
		t.Fatalf("previous inventory was not preserved exactly: %+v, %v", items, err)
	}
	meta, err := q.GetInventorySnapshot(ctx)
	if err != nil || meta.ReportDate != "2026-12-24" || meta.ItemCount != 1 {
		t.Fatalf("previous metadata was not preserved: %+v, %v", meta, err)
	}
	if _, err := db.Exec("DROP TRIGGER reject_incoming"); err != nil {
		t.Fatal(err)
	}
	reader, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Rollback() }()
	before := q.WithTx(reader)
	if meta, err := before.GetInventorySnapshot(ctx); err != nil || meta.ReportDate != "2026-12-24" {
		t.Fatalf("open read snapshot: %+v, %v", meta, err)
	}
	if p, err := Refresh(ctx, path, next, approve); err != nil || !p.Committed {
		t.Fatalf("replacement: %+v, %v", p, err)
	}
	oldItems, err := before.ListInventoryItems(ctx, "BAS")
	if err != nil || len(oldItems) != 1 || oldItems[0].Sku != "0001" {
		t.Fatalf("reader opened before refresh saw mixed inventory: %+v, %v", oldItems, err)
	}
	items, err = q.ListInventoryItems(ctx, "BAS")
	if err != nil || len(items) != 2 || items[0].Sku != "BAD" || items[1].Sku != "NEW" {
		t.Fatalf("replacement did not remove the old SKU: %+v, %v", items, err)
	}
}
