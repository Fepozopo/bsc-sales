package web

import (
	"bytes"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Fepozopo/bsc-sales/internal/access"
	"github.com/xuri/excelize/v2"
)

// TestHotSheetAccess verifies the picker, attachment scope and cache through
// Cloudflare Access, including cross-account reuse, revocation and cross-source
// demand. A successful download also produces a safe operational log.
func TestHotSheetAccess(t *testing.T) {
	ctx := t.Context()
	db := testDB(t)
	if _, err := db.ExecContext(ctx, `
		INSERT INTO inventory_snapshot VALUES (1, '2026-04-15', '2026-04-16T00:00:00Z', 'snapshot.xlsx', 3, 3);
		INSERT INTO sku_inventory VALUES
		  ('BAS-01', 'BAS', '', 'Carryover', 'BAS card', '', '0012345', '', '', '', 0, 40000,0,0,0,12000,0,1200,123000,0,99900),
		  ('ASC-01', 'ASC', '', 'Carryover', 'ASC card', '', '', '', '', '', 0, 0,0,0,0,0,0,0,0,0,0),
		  ('NON-01', 'NON', '', 'Carryover', 'NON card', '', '', '', '', '', 0, 0,0,0,0,0,0,0,0,0,0);
		INSERT INTO orders (invoice_no, erp_invoice_type, invoice_date, customer_no, bill_to_name,
			salesperson_no, ship_to_address_id, ship_to_name, sales_source, effective_sales_source)
		  VALUES ('TEST-IN', 'IN', '2026-01-02', '00042', 'Private company name', '007', 1, 'Private ship-to', 'ASC', 'ASC'),
		         ('TEST-CM', 'CM', '2026-01-03', '00042', 'Private company name', '007', 1, 'Private ship-to', 'ASC', 'ASC'),
		         ('TEST-LATE', 'IN', '2026-04-01', '00042', 'Private company name', '007', 1, 'Private ship-to', 'ASC', 'ASC');
		INSERT INTO order_sales_sources
		  SELECT order_id, 'ASC' FROM orders WHERE invoice_no LIKE 'TEST-%';
		INSERT INTO order_lines (order_id, item_code, item_code_desc, quantity_shipped, unit_price, extension_amount)
		  SELECT order_id, 'bas-01', 'Kit component', CASE erp_invoice_type WHEN 'CM' THEN -10000 ELSE 40000 END, 0, 0
		  FROM orders WHERE invoice_no LIKE 'TEST-%';
	`); err != nil {
		t.Fatal(err)
	}
	store, err := access.Open(ctx, filepath.Join(t.TempDir(), "access.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	const email = "operator@example.com"
	if err := store.SetApproval(ctx, email, email, true); err != nil {
		t.Fatal(err)
	}
	cacheDir := filepath.Join(t.TempDir(), "hot-sheets")
	reports, signer := testAccess(t, NewHandler(db, HotSheetCache{Directory: cacheDir}), store)
	token := testAccessToken(t, signer, email, email, nil)
	grant := func(scope access.SalesScope) {
		t.Helper()
		if err := store.SetSalesScope(ctx, email, scope); err != nil {
			t.Fatal(err)
		}
	}
	var logs bytes.Buffer
	handler := WithRequestLogging(reports,
		slog.New(slog.NewJSONHandler(&logs, nil)), time.Hour)
	get := func(path string, signedIn bool, status int) *httptest.ResponseRecorder {
		t.Helper()
		logs.Reset()
		request := httptest.NewRequest(http.MethodGet, path, nil)
		if signedIn {
			request.Header.Set(accessAssertion, token)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, request)
		if w.Code != status {
			t.Fatalf("%s: status %d; want %d", path, w.Code, status)
		}
		return w
	}
	const download = "/hot-sheet/download?product_line="
	get(download+"BAS", false, http.StatusUnauthorized)
	get(download+"BAS", true, http.StatusNotFound)
	grant(access.SalesScope{Sources: []string{"", "BAS", "NON"}})
	get(download+"BAS", true, http.StatusNotFound)
	grant(access.SalesScope{Sources: []string{"BSC"}})
	body := get("/hot-sheet?source=ASC", true, http.StatusOK).Body.String()
	requireText(t, body, "<dt>Inventory snapshot</dt>", `<time datetime="2026-04-15">2026-04-15</time>`,
		"Invoice history is assumed current through the inventory snapshot date.", `<option value="BAS">`)
	requireText(t, body, `id="hot-sheet-download"`, `id="hot-sheet-status" role="status"`, `src="/hot-sheet.js"`)
	excludeText(t, body, `<option value="ASC">`, `<option value="NON">`)
	get("/hot-sheet.js", true, http.StatusOK)
	get(download+"ASC&source=ASC", true, http.StatusNotFound)
	get(download+"BAS&product_line=ASC", true, http.StatusNotFound)
	get(download, true, http.StatusNotFound)
	get("/invoices/TEST-IN/IN", true, http.StatusNotFound)
	res := get(download+"BAS", true, http.StatusOK)
	verifyRequestEvent(t, &logs, res, "GET /hot-sheet/download", "INFO")
	excludeText(t, logs.String(), email, token, "product_line", "BAS_hotsheet")
	requireText(t, res.Header().Get("Content-Disposition"), "BAS_hotsheet_20260415.xlsx")
	if res.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("download is cacheable")
	}
	// A different account with the same grant receives the existing disk copy.
	cachedFile := func() string {
		t.Helper()
		entries, err := os.ReadDir(cacheDir)
		if err != nil || len(entries) != 1 {
			t.Fatalf("Hot Sheet cache contains %d entries, error %v; want one workbook", len(entries), err)
		}
		info, err := entries[0].Info()
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("cached workbook mode = %v; want owner-only read/write", info.Mode())
		}
		return filepath.Join(cacheDir, entries[0].Name())
	}
	cached := cachedFile()
	before, err := os.Stat(cached)
	if err != nil {
		t.Fatal(err)
	}
	const otherEmail = "teammate@example.com"
	if err := store.SetApproval(ctx, otherEmail, otherEmail, true); err != nil {
		t.Fatal(err)
	}
	operatorToken := token
	token = testAccessToken(t, signer, otherEmail, otherEmail, nil)
	get(download+"BAS", true, http.StatusNotFound)
	if err := store.SetSalesScope(ctx, otherEmail, access.SalesScope{Sources: []string{"BSC"}}); err != nil {
		t.Fatal(err)
	}
	reused := get(download+"BAS", true, http.StatusOK)
	after, err := os.Stat(cached)
	if err != nil || !os.SameFile(before, after) || !bytes.Equal(res.Body.Bytes(), reused.Body.Bytes()) {
		t.Fatalf("second account did not reuse the cached workbook (stat error %v)", err)
	}
	token = operatorToken
	if err := os.Remove(cached); err != nil {
		t.Fatal(err)
	}
	get(download+"BAS", true, http.StatusOK)
	if got := cachedFile(); got != cached {
		t.Fatalf("regenerated workbook = %q; want %q", got, cached)
	}
	book, err := excelize.OpenReader(res.Body, excelize.Options{RawCellValue: true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = book.Close() }()
	for _, cell := range []struct{ sheet, address, want string }{
		{"All Products", "A2", "BAS-01"},
		{"All Products", "A3", ""},
		{"All Products", "M2", "0012345"},
		{"All Products", "Q2", "12"},
		{"MTO", "L2", "3"},
	} {
		if got, err := book.GetCellValue(cell.sheet, cell.address); err != nil || got != cell.want {
			t.Fatalf("%s %s = %q, %v; want %q", cell.sheet, cell.address, got, err, cell.want)
		}
	}
	// 40 units in January, February and March zeroes, and a 40/3 fallback
	// for each of the nine missing calendar months. The credit did not ship.
	value, err := book.GetCellValue("MTO", "F2")
	demand, parseErr := strconv.ParseFloat(value, 64)
	if err != nil || parseErr != nil || math.Abs(demand-160) > 1e-9 {
		t.Fatalf("12-month demand = %q, %v; want 160", value, err)
	}

	// A missed invoice refresh must shorten forecast history without changing
	// the inventory snapshot or reporting a second month of zero shipments.
	recordFixtureCoverage(t, db, "2026-01-31")
	body = get("/hot-sheet", true, http.StatusOK).Body.String()
	requireText(t, body, `<dt>Inventory snapshot</dt><dd><time datetime="2026-04-15">2026-04-15</time>`,
		`<dt>Invoice history through</dt><dd><time datetime="2026-01-31">2026-01-31</time>`)
	checkWorkbook := func(months, onHand string) {
		t.Helper()
		book, err := excelize.OpenReader(get(download+"BAS", true, http.StatusOK).Body, excelize.Options{RawCellValue: true})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = book.Close() }()
		if got, err := book.GetCellValue("MTO", "L2"); err != nil || got != months {
			t.Fatalf("forecast history months = %q, %v; want %s", got, err, months)
		}
		if got, err := book.GetCellValue("MTO", "B2"); err != nil || got != onHand {
			t.Fatalf("on-hand units = %q, %v; want %s", got, err, onHand)
		}
	}
	checkWorkbook("1", "40")
	if got := cachedFile(); got == cached {
		t.Fatal("invoice coverage update reused the previous workbook")
	}
	recordFixtureCoverage(t, db, "2026-04-15")
	body = get("/hot-sheet", true, http.StatusOK).Body.String()
	requireText(t, body, "<dt>Inventory and invoice history through</dt>", `<time datetime="2026-04-15">2026-04-15</time>`)
	excludeText(t, body, "assumed")
	recordFixtureCoverage(t, db, "2026-04-30")
	body = get("/hot-sheet", true, http.StatusOK).Body.String()
	requireText(t, body, `<dt>Inventory snapshot</dt><dd><time datetime="2026-04-15">2026-04-15</time>`,
		`<dt>Invoice history through</dt><dd><time datetime="2026-04-30">2026-04-30</time>`)
	checkWorkbook("3", "40")

	// A successful backfill can invalidate the cache without extending coverage.
	cached = cachedFile()
	recordFixtureCoverage(t, db, "2026-04-30")
	checkWorkbook("3", "40")
	if got := cachedFile(); got == cached {
		t.Fatal("same-coverage invoice import reused the previous workbook")
	}

	// Replacing inventory for the same report date must still refresh the file.
	cached = cachedFile()
	if _, err := db.ExecContext(ctx, `
		UPDATE sku_inventory SET on_hand = 71000 WHERE sku = 'BAS-01';
		UPDATE inventory_snapshot SET imported_at = '2026-04-17T00:00:00Z';
	`); err != nil {
		t.Fatal(err)
	}
	checkWorkbook("3", "71")
	if got := cachedFile(); got == cached {
		t.Fatal("same-date inventory update reused the previous workbook")
	}

	grant(access.SalesScope{All: true})
	get(download+"NON", true, http.StatusNotFound)
	get(download+"ASC", true, http.StatusOK)
	grant(access.SalesScope{})
	get(download+"BAS", true, http.StatusNotFound)
	if err := store.SetApproval(ctx, email, "", false); err != nil {
		t.Fatal(err)
	}
	get(download+"BAS", true, http.StatusForbidden)
}

// TestHotSheetDownloadQueue verifies that queued requests time out and excess
// requests get an immediate retry response without reaching the reporting database.
func TestHotSheetDownloadQueue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := site{
			hotSheetRequests:     make(chan struct{}, hotSheetRequestLimit),
			hotSheetDownloadSlot: make(chan struct{}, 1),
		}
		// Hold the slot to represent a download already in progress.
		s.hotSheetRequests <- struct{}{}
		s.hotSheetDownloadSlot <- struct{}{}

		download := func() *httptest.ResponseRecorder {
			request := httptest.NewRequest(http.MethodGet, "/hot-sheet/download?product_line=BAS", nil)
			response := httptest.NewRecorder()
			serveAccountReports(response, request, http.HandlerFunc(s.downloadHotSheet),
				access.Account{Scope: access.SalesScope{All: true}})
			return response
		}
		const waitingRequests = 3
		waiting := make(chan *httptest.ResponseRecorder, waitingRequests)
		start := time.Now()
		for range waitingRequests {
			go func() { waiting <- download() }()
		}
		synctest.Wait()

		overflow := download()
		if overflow.Code != http.StatusServiceUnavailable || overflow.Header().Get("Retry-After") != "5" {
			t.Fatalf("overflow got status %d and Retry-After %q; want 503 and 5", overflow.Code, overflow.Header().Get("Retry-After"))
		}
		if elapsed := time.Since(start); elapsed != 0 {
			t.Fatalf("overflow waited %v; want an immediate response", elapsed)
		}
		for range waitingRequests {
			response := <-waiting
			if response.Code != http.StatusServiceUnavailable {
				t.Fatalf("queued download got status %d; want 503", response.Code)
			}
		}
		if elapsed := time.Since(start); elapsed != 20*time.Second {
			t.Fatalf("queued downloads waited %v; want 20 seconds", elapsed)
		}
	})
}
