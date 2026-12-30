package web

import (
	"database/sql"
	_ "embed"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Fepozopo/bsc-sales/internal/access"
	_ "modernc.org/sqlite" // Register the SQLite driver for the fixture database.
)

//go:embed testdata/seed.sql
var seedSQL string

// TestHome checks the search form, report destinations, and old filtered bookmarks.
func TestHome(t *testing.T) {
	site := NewHandler(nil, HotSheetCache{})
	body := getPage(t, site, "/", http.StatusOK)
	requireText(t, body, `method="get" action="/invoices"`, `name="q"`,
		`href="/invoices"`, `href="/inactive-customers"`, `href="/sales-map"`, `href="/sales-trends"`)
	excludeText(t, body, "<table>")
	nav := strings.SplitN(body, `<nav class="main-nav" aria-label="Main navigation">`, 2)
	cards := strings.SplitN(body, `<div class="report-cards">`, 2)
	if len(nav) != 2 || !strings.HasPrefix(strings.TrimSpace(nav[1]), `<a href="/items">Items</a>`) {
		t.Error("Items should be first in the main navigation")
	}
	if len(cards) != 2 || !strings.HasPrefix(strings.TrimSpace(cards[1]), `<a class="panel" href="/items">`) {
		t.Error("Items should be first in Browse reports")
	}

	const query = "q=000101&source=NORTH&source="
	response := httptest.NewRecorder()
	site.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/?"+query, nil))
	if location := response.Header().Get("Location"); response.Code != http.StatusFound || location != "/invoices?"+query {
		t.Fatalf("legacy search returned %d with Location %q, want 302 to /invoices?%s", response.Code, location, query)
	}
}

// TestInvoiceExplorer exercises invoice grouping, exact identifiers, filtering,
// signed extension amounts, and complete details through the SQLite-backed routes.
func TestInvoiceExplorer(t *testing.T) {
	site := testSite(t)
	for _, tc := range []struct {
		name    string
		target  string
		numbers []string
		total   string
	}{
		{"one row per invoice", "/invoices", []string{"000108", "000107", "000105", "000104", "000103", "000102", "000101", "000106"}, "$335.00"},
		{"partial bill-to name", "/invoices?q=nIPeR", []string{"000103", "000102", "000101"}, "$193.00"},
		{"exact customer number", "/invoices?q=00042", []string{"000103", "000102", "000101"}, "$193.00"},
		{"exact invoice number", "/invoices?q=000101", []string{"000101"}, "$100.00"},
		{"shortened identifier", "/invoices?q=101", nil, "$0.00"},
		{"search excludes ship-to names", "/invoices?q=Juniper+Receiving", nil, "$0.00"},
		{"SKU includes credit and both salespeople", "/invoices?sku=PAD-01", []string{"000105", "000104", "000103", "000101"}, "$150.00"},
		{"SKU ignores case", "/invoices?sku=pAd-01", []string{"000105", "000104", "000103", "000101"}, "$150.00"},
		{"exact salesperson number", "/invoices?salesperson=007", []string{"000102", "000101"}, "$118.00"},
		{"partial salesperson name", "/invoices?salesperson=rIv", []string{"000102", "000101"}, "$118.00"},
		{"partial numeric salesperson number", "/invoices?salesperson=07", []string{"000102", "000101"}, "$118.00"},
		{"case-insensitive rep group prefix", "/invoices?salesperson=nw", []string{"000108", "000107", "000106"}, "$82.00"},
		{"customer and salesperson name", "/invoices?q=00042&salesperson=chen", []string{"000103"}, "$75.00"},
		{"search with salesperson and SKU", "/invoices?q=juniper&salesperson=riv&sku=PAD-01", []string{"000101"}, "$30.00"},
		{"inclusive date filters with SKU", "/invoices?from=2026-05-14&to=2026-05-14&sku=PAD-01", []string{"000103"}, "$60.00"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := getPage(t, site, tc.target, http.StatusOK)
			requireText(t, body, tc.total)
			if count := strings.Count(body, `href="/invoices/`); count != len(tc.numbers) {
				t.Fatalf("%s rendered %d invoice links, want %d", tc.target, count, len(tc.numbers))
			}
			for _, no := range tc.numbers {
				link := `href="/invoices/` + no + `"`
				if count := strings.Count(body, link); count != 1 {
					t.Errorf("%s rendered %d links to invoice %s, want 1", tc.target, count, no)
				}
			}
			if len(tc.numbers) == 0 {
				requireText(t, body, "No invoices match", `href="/invoices">Clear all filters and search`)
			}
		})
	}

	body := getPage(t, site, "/invoices?q=juniper&salesperson=riv", http.StatusOK)
	requireText(t, body, `<input name="q" value="juniper"`, `<input name="salesperson" value="riv"`)

	body = getPage(t, site, "/invoices/000101?sku=PAD-01", http.StatusOK)
	requireText(t, body, "Invoice 000101", `href="/customers/00042"`, "Juniper Receiving",
		"Suite 100", "Pocket notepad", "Counter display box", "$30.00", "$70.00", "$100.00")
	getPage(t, site, "/invoices/101", http.StatusNotFound)
}

// TestReportPagination checks numbered and sequential navigation while totals
// remain over every filtered document and each table stays capped at one page.
func TestReportPagination(t *testing.T) {
	db := testDB(t)
	if _, err := db.ExecContext(t.Context(), `
		WITH RECURSIVE ids(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM ids WHERE i < 353)
		INSERT INTO orders (order_id, invoice_no, invoice_date, customer_no, bill_to_name, salesperson_no,
		                    ship_to_address_id, ship_to_name, document_type, invoice_total)
		SELECT 100+i, printf('PG%03d', i), CASE WHEN i = 353 THEN '2026-12-02' ELSE '2026-12-01' END,
		       '00042', 'Juniper Paper Co.', '007',
		       2, 'Juniper Receiving', 'purchase', 3000 FROM ids;
		INSERT INTO order_sales_sources SELECT order_id, 'NORTH' FROM orders WHERE order_id > 100;
		INSERT INTO order_lines (order_id, item_code, item_code_desc, quantity_shipped, unit_price, extension_amount)
		SELECT order_id, 'PAD-01', 'Pocket notepad', 1000, 20000000, 2000 FROM orders WHERE order_id > 100
		UNION ALL
		SELECT order_id, 'INK-03', 'Indigo ink refill', 1000, 10000000, 1000 FROM orders WHERE order_id > 100;
	`); err != nil {
		t.Fatalf("seed pagination fixture: %v", err)
	}
	site := NewPreviewHandler(db)

	item := getPage(t, site, "/items?sku=pad-01&source=NORTH", http.StatusOK)
	const nextItemPage = "/items?invoice_page=2&sku=pad-01&source=NORTH"
	requireText(t, html.UnescapeString(item), "Showing 1–50 of 356",
		`href="`+nextItemPage+`#invoice-history" rel="next"`, `href="/invoices/PG304?source=NORTH"`)
	excludeText(t, item, "/invoices/PG303")
	item = getPage(t, site, nextItemPage, http.StatusOK)
	requireText(t, item, "Showing 51–100 of 356", `href="/invoices/PG303?source=NORTH"`)
	excludeText(t, item, "/invoices/PG304")

	for _, tc := range []struct{ name, path, total string }{
		{"invoice SKU results", "/invoices?from=2026-12-01&sku=pad-01&source=NORTH", "Matching item sales <strong>$7,060.00</strong>"},
		{"ZIP invoices", "/sales-map?from=2026-12-01&source=NORTH&state=OR&zip=97201", "<dt>Net sales</dt><dd>$10,590.00</dd>"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first := getPage(t, site, tc.path, http.StatusOK)
			requireText(t, first, tc.total, "Showing 1–50 of 353", `/invoices/PG304?source=NORTH`,
				`aria-current="page">1`, `aria-label="Page 5"`, `name="page" min="1" max="8" value="1"`,
				`<input type="hidden" name="source" value="NORTH">`)
			excludeText(t, first, "/invoices/PG303", `aria-label="Page 6"`)
			if count := strings.Count(first, `href="/invoices/PG`); count != 50 {
				t.Errorf("page 1 rendered %d invoices, want 50", count)
			}
			const nextLink = `" rel="next">Next`
			if strings.Count(first, nextLink) != 2 ||
				strings.Index(first, nextLink) > strings.Index(first, "<table>") ||
				strings.LastIndex(first, nextLink) < strings.Index(first, "</table>") {
				t.Fatal("expected Next links above and below the table")
			}
			beforeLink, _, found := strings.Cut(first, nextLink)
			linkStart := strings.LastIndex(beforeLink, `href="`)
			if !found || linkStart < 0 {
				t.Fatal("missing next page link")
			}
			next := html.UnescapeString(beforeLink[linkStart+len(`href="`):])
			second := getPage(t, site, next, http.StatusOK)
			requireText(t, second, tc.total, "Showing 51–100 of 353", `/invoices/PG303?source=NORTH`,
				`aria-current="page">2`, `rel="prev"`)
			if count := strings.Count(second, `rel="prev"`); count != 2 {
				t.Errorf("page 2 rendered %d Previous links, want 2", count)
			}
			excludeText(t, second, "/invoices/PG304", "/invoices/PG253")

			beforeLast, _, found := strings.Cut(first, `" aria-label="Page 8">8`)
			linkStart = strings.LastIndex(beforeLast, `href="`)
			if !found || linkStart < 0 {
				t.Fatal("missing numbered link to the last page")
			}
			last := getPage(t, site, html.UnescapeString(beforeLast[linkStart+len(`href="`):]), http.StatusOK)
			requireText(t, last, tc.total, "Showing 351–353 of 353", `/invoices/PG003?source=NORTH`, `aria-current="page">8`)
			excludeText(t, last, "/invoices/PG004", `rel="next"`)
			if count := strings.Count(last, `href="/invoices/PG`); count != 3 {
				t.Errorf("last page rendered %d invoices, want 3", count)
			}
			getPage(t, site, tc.path+"&page=9", http.StatusFound)
			getPage(t, site, tc.path+"&page=0", http.StatusBadRequest)
		})
	}

	t.Run("customer histories page independently", func(t *testing.T) {
		const target = "/customers/00042?address_q=Suite+200&from=2026-12-01&source=NORTH"
		for _, tc := range []struct {
			query, invoiceRange, itemRange, invoiceLink, itemLink string
		}{
			{"", "Showing 1–50 of 353", "Showing 1–50 of 706", "PG353", "PG353"},
			{"&invoice_page=2", "Showing 51–100 of 353", "Showing 1–50 of 706", "PG303", "PG353"},
			{"&invoice_page=2&item_page=2", "Showing 51–100 of 353", "Showing 51–100 of 706", "PG303", "PG328"},
		} {
			body := getPage(t, site, target+tc.query, http.StatusOK)
			requireText(t, body, `Total sales <strong>$10,590.00</strong>`,
				`Latest invoice <strong><time datetime="2026-12-02">2026-12-02</time>`)
			invoices, items, found := strings.Cut(body, `<h2 id="item-history">Item history</h2>`)
			if !found {
				t.Fatal("missing item history")
			}
			requireText(t, invoices, tc.invoiceRange, `href="/invoices/`+tc.invoiceLink+`?source=NORTH"`)
			requireText(t, items, tc.itemRange, `href="/invoices/`+tc.itemLink+`?source=NORTH"`)
			for _, history := range []struct{ name, body string }{{"invoice", invoices}, {"item", items}} {
				if count := strings.Count(history.body, `href="/invoices/PG`); count != 50 {
					t.Errorf("%s history (%q) rendered %d rows, want 50", history.name, tc.query, count)
				}
			}
		}

		body := getPage(t, site, target+"&invoice_page=2&item_page=2", http.StatusOK)
		requireText(t, html.UnescapeString(body),
			`href="/customers/00042?address_q=Suite+200&from=2026-12-01&invoice_page=3&item_page=2&source=NORTH#invoice-history" rel="next"`,
			`href="/customers/00042?address_q=Suite+200&from=2026-12-01&invoice_page=2&item_page=3&source=NORTH#item-history" rel="next"`)
		requireText(t, body,
			`name="item_page" min="1" max="15" value="2"`,
			`<input type="hidden" name="invoice_page" value="2">`)
		response := httptest.NewRecorder()
		site.ServeHTTP(response, httptest.NewRequest(http.MethodGet, target+"&invoice_page=9&item_page=2", nil))
		const wantLocation = "/customers/00042?address_q=Suite+200&from=2026-12-01&item_page=2&source=NORTH"
		if location := response.Header().Get("Location"); response.Code != http.StatusFound || location != wantLocation {
			t.Errorf("out-of-range invoice page returned %d with Location %q, want 302 to %q", response.Code, location, wantLocation)
		}
		getPage(t, site, target+"&item_page=0", http.StatusBadRequest)

		body = getPage(t, site, target+"&sku=pad-01&item_page=8", http.StatusOK)
		requireText(t, html.UnescapeString(body), "Matching item sales <strong>$7,060.00</strong>",
			"Showing 351–353 of 353",
			`href="/customers/00042?address_q=Suite+200&from=2026-12-01&item_page=7&sku=pad-01&source=NORTH#item-history"`)
		excludeText(t, body, "Indigo ink refill", "of 706")
	})
}

// TestMoneyGroupsThousands covers positive and negative USD totals and the
// leading zero needed for negative amounts below one dollar.
func TestMoneyGroupsThousands(t *testing.T) {
	for _, tc := range []struct {
		cents int64
		want  string
	}{
		{123456789, "$1,234,567.89"},
		{-123456789, "-$1,234,567.89"},
		{-1, "-$0.01"},
	} {
		if got := money(tc.cents); got != tc.want {
			t.Errorf("money(%d) = %q, want %q", tc.cents, got, tc.want)
		}
	}
}

// TestTypedInvoiceLinks checks that invoices and credits with the same number
// link to separate documents and an ambiguous number-only URL picks neither.
func TestTypedInvoiceLinks(t *testing.T) {
	db := testDB(t)
	if _, err := db.ExecContext(t.Context(), `
		UPDATE orders SET erp_invoice_type = 'IN' WHERE order_id = 1;
		INSERT INTO orders (order_id, invoice_no, invoice_date, customer_no, bill_to_name, salesperson_no,
		                    ship_to_address_id, ship_to_name, document_type, erp_invoice_type, invoice_total)
		SELECT 9, invoice_no, invoice_date, customer_no, bill_to_name, salesperson_no,
		       ship_to_address_id, ship_to_name, 'credit', 'CM', -200
		FROM orders WHERE order_id = 1;
		INSERT INTO order_sales_sources VALUES (9, 'NORTH');
		INSERT INTO order_lines (order_id, item_code, item_code_desc, quantity_shipped, unit_price, extension_amount)
		VALUES (9, 'CREDIT', 'Returned sample', -1000, 2000000, -200);
	`); err != nil {
		t.Fatalf("add typed invoice fixture: %v", err)
	}
	site := NewPreviewHandler(db)
	body := getPage(t, site, "/invoices?q=000101&source=NORTH", http.StatusOK)
	requireText(t, body, `href="/invoices/000101/IN?source=NORTH"`, `href="/invoices/000101/CM?source=NORTH"`)
	getPage(t, site, "/invoices/000101?source=NORTH", http.StatusFound)
	body = getPage(t, site, "/invoices/000101/CM?source=NORTH", http.StatusOK)
	requireText(t, body, "Returned sample", "-$2.00")
	excludeText(t, body, "Pocket notepad")
	body = getPage(t, site, "/invoices/000101/IN?source=NORTH", http.StatusOK)
	requireText(t, body, "Pocket notepad", "$100.00")
	excludeText(t, body, "Returned sample")
}

// TestSalesSourceFilter checks that the same source selection filters reporting
// routes and that matching a linked pair through multiple sources counts it once.
func TestSalesSourceFilter(t *testing.T) {
	site := testSite(t)

	for _, tc := range []struct {
		query string
		total string
		links int
	}{
		{"source=NORTH", "$178.00", 4},
		{"source=DIRECT", "$160.00", 4},
		{"source=NORTH&source=DIRECT", "$278.00", 6},
		{"source=", "$57.00", 2},
		{"source=unknown", "$0.00", 0},
	} {
		body := getPage(t, site, "/invoices?"+tc.query, http.StatusOK)
		requireText(t, body, "Total sales <strong>"+tc.total+"</strong>")
		if count := strings.Count(body, `href="/invoices/`); count != tc.links {
			t.Errorf("%s: rendered %d invoice links, want %d", tc.query, count, tc.links)
		}
	}

	body := getPage(t, site, "/invoices?source=NORTH&source=DIRECT&sku=pad-01&salesperson=01", http.StatusOK)
	requireText(t, body, `name="source" value="NORTH" checked`, `name="source" value="DIRECT" checked`,
		`Matching item sales <strong>$120.00</strong>`,
		`href="/invoices/000104?source=NORTH&amp;source=DIRECT"`,
		`href="/invoices/000105?source=NORTH&amp;source=DIRECT"`)
	excludeText(t, body, `href="/invoices/000101`, `name="source" value="" checked`)

	body = getPage(t, site, "/invoices?source=", http.StatusOK)
	requireText(t, body, `name="source" value="" checked`, "(Blank)", `href="/invoices/000106?source="`)

	body = getPage(t, site, "/salespeople/012?source=NORTH", http.StatusOK)
	requireText(t, body, `Total sales <strong>$60.00</strong>`, `href="/invoices/000105?source=NORTH"`)
	excludeText(t, body, `href="/invoices/000103`)

	body = getPage(t, site, "/customers/00042?source=DIRECT", http.StatusOK)
	requireText(t, body, `Total sales <strong>$75.00</strong>`, `href="/invoices/000103?source=DIRECT"`, "Kraft gift tag")
	excludeText(t, body, `href="/invoices/000101`, `href="/invoices/000102`, "Indigo ink refill")

	body = getPage(t, site, "/inactive-customers?cutoff=2026-05-09&source=NORTH", http.StatusOK)
	requireText(t, body, `href="/customers/00042?source=NORTH"`, `href="/invoices/000102?source=NORTH"`)
	excludeText(t, body, `href="/customers/00063`, `href="/invoices/000103`)

	body = getPage(t, site, "/invoices/000105?source=NORTH", http.StatusOK)
	requireText(t, body, "Full invoice total", "-$20.00", `href="/customers/00057?source=NORTH"`)
	getPage(t, site, "/invoices/000105?source=", http.StatusNotFound)

	body = getPage(t, site, "/sales-map?source=NORTH&source=DIRECT", http.StatusOK)
	requireText(t, body, `<dt>Invoice count</dt><dd>6</dd>`, `<dt>Net sales</dt><dd>$278.00</dd>`,
		`href="/sales-map?source=NORTH&amp;source=DIRECT&amp;state=OR"`,
		`<strong>0</strong> filtered invoices are off the map`)

	body = getPage(t, site, "/sales-map?source=NORTH&state=OR", http.StatusOK)
	requireText(t, body, `<dt>Invoice count</dt><dd>2</dd>`, `<dt>Net sales</dt><dd>$118.00</dd>`,
		`href="/sales-map?source=NORTH&amp;state=OR&amp;zip=97201"`)
}

// TestSalespersonHistory verifies the links from invoice views and the exact
// salesperson scope, ordering, and total on the destination page.
func TestSalespersonHistory(t *testing.T) {
	db := testDB(t)
	if _, err := db.ExecContext(t.Context(), "INSERT INTO salespeople VALUES ('FUTURE', 'Directory Only')"); err != nil {
		t.Fatal(err)
	}
	site := NewPreviewHandler(db)
	getPage(t, site, "/salespeople/FUTURE", http.StatusNotFound)
	for _, target := range []string{"/invoices", "/invoices/000103"} {
		body := getPage(t, site, target, http.StatusOK)
		requireText(t, body, `href="/salespeople/012">Morgan Chen</a>`)
	}

	body := getPage(t, site, "/salespeople/012", http.StatusOK)
	requireText(t, body, "<h1>Morgan Chen</h1>", "Salesperson 012", "$135.00",
		`href="/customers/00042"`, `href="/customers/00057"`)
	if count := strings.Count(body, `href="/invoices/`); count != 3 {
		t.Errorf("salesperson page rendered %d invoice links, want 3", count)
	}
	last := -1
	for _, invoiceNo := range []string{"000105", "000104", "000103"} {
		index := strings.Index(body, `href="/invoices/`+invoiceNo+`"`)
		if index <= last {
			t.Fatalf("invoice %s missing or out of order in salesperson history", invoiceNo)
		}
		last = index
	}
	body = getPage(t, site, "/salespeople/012?from=2026-05-18&to=2026-05-22", http.StatusOK)
	requireText(t, body, "Total sales <strong>$60.00</strong>", `name="from" value="2026-05-18"`,
		`name="to" value="2026-05-22"`, `href="/invoices/000104"`, `href="/invoices/000105"`)
	excludeText(t, body, `href="/invoices/000103"`, `href="/invoices/000101"`)

	body = getPage(t, site, "/salespeople/012?from=2026-05-22", http.StatusOK)
	requireText(t, body, "Total sales <strong>-$20.00</strong>", `href="/invoices/000105"`)
	excludeText(t, body, `href="/invoices/000104"`)

	body = getPage(t, site, "/salespeople/012?to=2026-05-01", http.StatusOK)
	requireText(t, body, "Total sales <strong>$0.00</strong>", "No invoices match")
	getPage(t, site, "/salespeople/012?from=2026-05-22&to=2026-05-18", http.StatusBadRequest)
	getPage(t, site, "/salespeople/12", http.StatusNotFound)
}

// TestInactiveCustomers verifies that the inclusive cutoff applies to the
// last purchase invoice, ignoring later credits and yielding one row per customer.
func TestInactiveCustomers(t *testing.T) {
	site := testSite(t)
	requireText(t, getPage(t, site, "/", http.StatusOK), `href="/inactive-customers">Inactive customers`)

	body := getPage(t, site, "/inactive-customers?cutoff=2026-05-09", http.StatusOK)
	requireText(t, body, `name="cutoff" value="2026-05-09"`, `href="/customers/00063">Blue Finch Supply`,
		`href="/invoices/000106"`, "2024-10-18")
	excludeText(t, body, `href="/customers/00042"`, `href="/customers/00057"`)

	body = getPage(t, site, "/inactive-customers?cutoff=2026-05-14", http.StatusOK)
	requireText(t, body, `href="/customers/00042">Juniper Paper Co.`, `href="/invoices/000103"`,
		`href="/customers/00063">Blue Finch Supply`)
	excludeText(t, body, `href="/invoices/000101"`, `href="/invoices/000102"`, `href="/customers/00057"`)
	if count := strings.Count(body, `href="/customers/00042"`); count != 1 {
		t.Errorf("inactive report rendered %d rows for Juniper, want 1", count)
	}

	body = getPage(t, site, "/inactive-customers?cutoff=2026-05-18", http.StatusOK)
	requireText(t, body, "Latest purchase invoice", `href="/customers/00057">Larkspur Books`,
		`<time datetime="2026-05-18">2026-05-18</time>`, `href="/invoices/000104"`)
	excludeText(t, body, "2026-05-22", `href="/invoices/000105"`, `href="/customers/00071"`)

	body = getPage(t, site, "/customers/00057", http.StatusOK)
	requireText(t, body, `href="/invoices/000105"`, "Total sales <strong>$60.00</strong>")

	body = getPage(t, site, "/inactive-customers?cutoff=2024-10-17", http.StatusOK)
	requireText(t, body, "No customers match this cutoff")
	getPage(t, site, "/inactive-customers?cutoff=2026-02-30", http.StatusBadRequest)
}

// TestInactiveCustomersPagination checks the row limit, full count, and cutoff
// and source filters across pages of the inactive customers report.
func TestInactiveCustomersPagination(t *testing.T) {
	db := testDB(t)
	if _, err := db.ExecContext(t.Context(), `
		WITH RECURSIVE ids(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM ids WHERE i < 53)
		INSERT INTO orders (order_id, invoice_no, invoice_date, customer_no, bill_to_name, salesperson_no,
		                    ship_to_address_id, ship_to_name, document_type, invoice_total)
		SELECT 100+i, printf('INV%03d', i), '2023-12-31', printf('IC%03d', i), printf('Customer %03d', i),
		       '007', 1, 'Test receiving', 'purchase', 1000 FROM ids;
		INSERT INTO order_sales_sources
		SELECT order_id, CASE WHEN order_id = 153 THEN 'DIRECT' ELSE 'NORTH' END FROM orders WHERE order_id > 100;
	`); err != nil {
		t.Fatalf("seed inactive customers: %v", err)
	}
	site := NewPreviewHandler(db)
	const target = "/inactive-customers?cutoff=2024-01-01&source=NORTH"
	first := getPage(t, site, target, http.StatusOK)
	requireText(t, first, "52 customers", "Showing 1–50 of 52", `href="/customers/IC001?source=NORTH"`,
		`href="/customers/IC050?source=NORTH"`,
		`href="/inactive-customers?cutoff=2024-01-01&amp;page=2&amp;source=NORTH" rel="next"`)
	excludeText(t, first, "/customers/IC051", "/customers/IC053")
	if count := strings.Count(first, `href="/customers/IC`); count != 50 {
		t.Errorf("first page has %d customer rows, want 50", count)
	}
	second := getPage(t, site, target+"&page=2", http.StatusOK)
	requireText(t, second, "52 customers", "Showing 51–52 of 52", `href="/customers/IC051?source=NORTH"`,
		`href="/customers/IC052?source=NORTH"`,
		`href="/inactive-customers?cutoff=2024-01-01&amp;source=NORTH" rel="prev"`)
	if count := strings.Count(second, `href="/customers/IC`); count != 2 {
		t.Errorf("second page has %d customer rows, want 2", count)
	}
	getPage(t, site, target+"&page=3", http.StatusFound)
	getPage(t, site, target+"&page=0", http.StatusBadRequest)
}

// TestCustomerHistory covers both history sections, newest-first ordering, and
// address selection when names vary or are shared by two locations.
func TestCustomerHistory(t *testing.T) {
	site := testSite(t)
	body := getPage(t, site, "/customers/00042", http.StatusOK)
	requireText(t, body, "Juniper Paper Co.", "All ship-to addresses", "Total sales <strong>$193.00</strong>",
		`<time datetime="2026-05-14">2026-05-14</time></strong>`,
		`name="address_q"`)
	excludeText(t, body, "<select", `aria-label="Matching ship-to addresses"`)
	invoices, items, ok := strings.Cut(body, `<h2 id="item-history">Item history</h2>`)
	if !ok {
		t.Fatal("missing item history")
	}
	for _, history := range []string{invoices, items} {
		latest := strings.Index(history, `href="/invoices/000103"`)
		middle := strings.Index(history, `href="/invoices/000102"`)
		oldest := strings.Index(history, `href="/invoices/000101"`)
		if latest < 0 || latest >= middle || middle >= oldest {
			t.Fatalf("Juniper history has missing or misordered invoice links: %d, %d, %d", latest, middle, oldest)
		}
		excludeText(t, history, `href="/invoices/000104"`, `href="/invoices/000105"`, `href="/invoices/000106"`, "Desk ruler")
	}
	requireText(t, items, "Indigo ink refill", `class="number">1.5</td>`, "Kraft gift tag")

	body = getPage(t, site, "/customers/00042?address=1", http.StatusOK)
	requireText(t, body, `name="address" value="1"`, `<time datetime="2026-05-09">2026-05-09</time></strong>`,
		"Total sales <strong>$118.00</strong>")
	excludeText(t, body, `href="/invoices/000103"`, "2026-05-14", "Kraft gift tag")
	invoices, items, _ = strings.Cut(body, `<h2 id="item-history">Item history</h2>`)
	requireText(t, invoices, "Juniper Receiving", "Juniper Studio",
		`href="/invoices/000101"`, `href="/invoices/000102"`)
	requireText(t, items, "Pocket notepad", "Counter display box", "Indigo ink refill",
		`href="/invoices/000101"`, `href="/invoices/000102"`)

	body = getPage(t, site, "/customers/00042?from=2026-05-09&to=2026-05-14&address=1", http.StatusOK)
	requireText(t, body, "Total sales <strong>$18.00</strong>", `name="address" value="1"`,
		`name="from" value="2026-05-09"`, `name="to" value="2026-05-14"`,
		`<time datetime="2026-05-09">2026-05-09</time></strong>`)
	excludeText(t, body, `href="/invoices/000101"`, `href="/invoices/000103"`, "Pocket notepad", "Kraft gift tag")
	invoices, items, _ = strings.Cut(body, `<h2 id="item-history">Item history</h2>`)
	requireText(t, invoices, `href="/invoices/000102"`)
	requireText(t, items, `href="/invoices/000102"`, "Indigo ink refill")

	body = getPage(t, site, "/customers/00042?to=2026-05-04", http.StatusOK)
	requireText(t, body, "Total sales <strong>$100.00</strong>",
		`<time datetime="2026-05-04">2026-05-04</time></strong>`, "Counter display box")
	excludeText(t, body, `href="/invoices/000102"`, `href="/invoices/000103"`, "Indigo ink refill")

	body = getPage(t, site, "/customers/00042?from=2026-06-01", http.StatusOK)
	requireText(t, body, "Total sales <strong>$0.00</strong>", "No invoices match", "No items match")
	excludeText(t, body, `href="/invoices/`)
	getPage(t, site, "/customers/00042?to=2026-02-30", http.StatusBadRequest)
	getPage(t, site, "/customers/00042?address=3", http.StatusNotFound)
	getPage(t, site, "/customers/42", http.StatusNotFound)
}

// TestCustomerAddressSearch checks partial matching across locations, historical names,
// and how the search combines with the other history filters.
func TestCustomerAddressSearch(t *testing.T) {
	site := testSite(t)
	body := getPage(t, site, "/customers/00042?address_q=rEcEiV", http.StatusOK)
	requireText(t, body, "Total sales <strong>$193.00</strong>", "Indigo ink refill", "Kraft gift tag")

	body = getPage(t, site, "/customers/00042?address_q=suite+100", http.StatusOK)
	requireText(t, body, "Total sales <strong>$118.00</strong>",
		`<time datetime="2026-05-09">2026-05-09</time></strong>`, "Pocket notepad", "Indigo ink refill")
	excludeText(t, body, "/invoices/000103", "Kraft gift tag")

	body = getPage(t, site, "/customers/00042?address_q=1200&address=1", http.StatusOK)
	requireText(t, body, "Total sales <strong>$75.00</strong>", "Kraft gift tag")
	excludeText(t, body, "/invoices/000101", "/invoices/000102")

	const filters = "from=2026-05-09&source=NORTH&to=2026-05-14"
	body = getPage(t, site, "/customers/00042?"+filters+"&address_q=portl", http.StatusOK)
	requireText(t, body, "Total sales <strong>$18.00</strong>", "Indigo ink refill",
		`href="/customers/00042?from=2026-05-09&amp;source=NORTH&amp;to=2026-05-14">Clear ship-to`,
		`href="/customers/00042?address_q=portl&amp;source=NORTH">Clear dates`)
	excludeText(t, body, "Pocket notepad", "Kraft gift tag")

	body = getPage(t, site, "/customers/00042?address_q=impossible", http.StatusOK)
	requireText(t, body, "Total sales <strong>$0.00</strong>", "No invoices match", "No items match")
	excludeText(t, body, "/invoices/000101", "/invoices/000102", "/invoices/000103")
}

// TestCustomerSKUFilter checks that a complete SKU narrows both histories and totals,
// and that clearing one filter preserves the other selections.
func TestCustomerSKUFilter(t *testing.T) {
	site := testSite(t)
	body := getPage(t, site, "/customers/00042?sku=+pad-01+", http.StatusOK)
	requireText(t, body, `name="sku" value="pad-01"`, "Matching item sales <strong>$90.00</strong>",
		`class="number">$30.00</td>`, `class="number">$60.00</td>`, `href="/items?sku=PAD-01"`)
	excludeText(t, body, "/invoices/000102", "Counter display box", "Kraft gift tag")

	body = getPage(t, site, "/customers/00042?sku=PAD-01&address=1&from=2026-05-04&source=NORTH", http.StatusOK)
	requireText(t, body, "Matching item sales <strong>$30.00</strong>", `href="/items?sku=PAD-01&amp;source=NORTH"`,
		`href="/customers/00042?address=1&amp;from=2026-05-04&amp;source=NORTH">Clear item code`,
		`href="/customers/00042?address=1&amp;sku=PAD-01&amp;source=NORTH">Clear dates`,
		`href="/customers/00042?from=2026-05-04&amp;sku=PAD-01&amp;source=NORTH">Clear ship-to`)
	excludeText(t, body, "/invoices/000103")

	body = getPage(t, site, "/customers/00057?sku=PAD-01", http.StatusOK)
	requireText(t, body, "Matching item sales <strong>$60.00</strong>", "/invoices/000104", "/invoices/000105")
	body = getPage(t, site, "/customers/00042?sku=PAD", http.StatusOK)
	requireText(t, body, "No invoices match", "No items match")
}

// TestItemSearch checks the catalog search fields, item links, and account visibility.
func TestItemSearch(t *testing.T) {
	db := testDB(t)
	if _, err := db.ExecContext(t.Context(), `
		INSERT INTO inventory_snapshot VALUES (1, '2026-05-15', '2026-05-16T00:00:00Z', 'snapshot.xlsx', 53, 3);
		INSERT INTO sku_inventory VALUES
		  ('BOX/02', 'BAS', '', '', 'Blue Gift Box', '', '0012345', '', '', '', 0, 1000, 0, 0, 0, 0, 0, 0, 0, 0, 0),
		  ('SECRET-1', 'ASC', '', '', 'Secret Gift Box', '', '0012346', '', '', '', 0, 1000, 0, 0, 0, 0, 0, 0, 0, 0, 0),
		  ('HIDDEN-1', 'NON', '', '', 'Unmapped Gift Box', '', '0012347', '', '', '', 0, 1000, 0, 0, 0, 0, 0, 0, 0, 0, 0);
		WITH RECURSIVE items(n) AS (VALUES (1) UNION ALL SELECT n+1 FROM items WHERE n < 50)
		INSERT INTO sku_inventory
		SELECT printf('WRAP-%02d', n), 'BAS', '', '', 'Gift wrap', '', '', '', '', '', 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0
		FROM items;
	`); err != nil {
		t.Fatalf("seed item search: %v", err)
	}
	reports := NewHandler(db, HotSheetCache{})
	account := access.Account{Scope: access.SalesScope{Sources: []string{"BSC"}}}
	scoped := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		serveAccountReports(w, r, reports, account)
	})
	body := getPage(t, scoped, "/items", http.StatusOK)
	requireText(t, body, `<h1>Items</h1>`, "Showing 1–50 of 51")
	excludeText(t, body, "Secret Gift Box", "Unmapped Gift Box", "WRAP-50")

	body = getPage(t, scoped, "/items?q=gift&page=2", http.StatusOK)
	requireText(t, body, "Showing 51–51 of 51", "WRAP-50", `href="/items?q=gift" rel="prev"`)
	for _, query := range []string{"box%2F02", "+gIfT+bOx+", "0012345"} {
		body := getPage(t, scoped, "/items?q="+query+"&source=ASC", http.StatusOK)
		const itemURL = "/items?sku=BOX%2F02&source=ASC"
		requireText(t, html.UnescapeString(body), `href="`+itemURL+`">BOX/02</a>`, "Blue Gift Box", "0012345")
		excludeText(t, body, "SECRET-1", "0012346")
		requireText(t, getPage(t, scoped, itemURL, http.StatusOK), "<h1>Item BOX/02</h1>", "<dt>On hand</dt><dd>1</dd>")
	}
	body = getPage(t, scoped, "/items?q=SECRET-1&source=ASC", http.StatusOK)
	requireText(t, body, "No items match")
	excludeText(t, body, "Secret Gift Box", "0012346")
	requireText(t, getPage(t, reports, "/items", http.StatusOK), "No inventory items are available")
}

// TestItemDetails checks invoice history, inventory visibility, and the fallback
// when the published item is missing or restricted.
func TestItemDetails(t *testing.T) {
	db := testDB(t)
	preview := NewPreviewHandler(db)
	body := getPage(t, preview, "/invoices/000101?source=NORTH", http.StatusOK)
	requireText(t, body, `href="/items?sku=PAD-01&amp;source=NORTH"`)
	body = getPage(t, preview, "/items?sku=pad-01&source=NORTH", http.StatusOK)
	requireText(t, body, "Item PAD-01", "Pocket notepad", "Inventory details are unavailable",
		`href="/invoices?sku=PAD-01&amp;source=NORTH"`)
	history := body
	for _, text := range []string{`id="invoice-history"`, `href="/invoices/000105?source=NORTH"`,
		`href="/invoices/000104?source=NORTH"`, `href="/invoices/000101?source=NORTH"`} {
		_, after, found := strings.Cut(history, text)
		if !found {
			t.Fatalf("expected %s in invoice history below the preceding entry", text)
		}
		history = after
	}
	requireText(t, body, "Matching item sales <strong>$90.00</strong>", `<td class="number">$30.00</td>`)
	excludeText(t, body, "/invoices/000102", "/invoices/000103", "$100.00")

	if _, err := db.ExecContext(t.Context(), `
		INSERT INTO inventory_snapshot VALUES (1, '2026-05-15', '2026-05-16T00:00:00Z', 'snapshot.xlsx', 2, 1);
		INSERT INTO sku_inventory VALUES
		  ('PAD-01', 'BAS', 'Stationery', 'Carryover', 'Stockroom notepad', 'Birthday', '0012345', 'Gold', 'A6', 'R01', 1, 40500, 20000, 7000, 2000, 0, 0, 0, 0, 0, 0),
		  ('A/B+1 #2', 'BAS', '', '', 'Inventory-only item', '', '', '', '', '', 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0);
	`); err != nil {
		t.Fatalf("seed item inventory: %v", err)
	}
	reports := NewHandler(db, HotSheetCache{})
	account := access.Account{Scope: access.SalesScope{Sources: []string{"NORTH"}}}
	scoped := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		serveAccountReports(w, r, reports, account)
	})
	body = getPage(t, scoped, "/items?sku=PAD-01&source=NORTH&source=BSC", http.StatusOK)
	requireText(t, body, "Pocket notepad", "Inventory details are unavailable")
	excludeText(t, body, "Stockroom notepad", "0012345", "Stationery", "40.5", "2026-05-15", "/invoices/000103")
	getPage(t, scoped, "/items?sku=A%2FB%2B1+%232&source=BSC", http.StatusNotFound)
	getPage(t, scoped, "/items?sku=TAG-04&source=DIRECT", http.StatusNotFound)
	getPage(t, preview, "/items?sku=missing", http.StatusNotFound)

	account.Scope.Sources = []string{"BSC"}
	body = getPage(t, scoped, "/items?sku=pad-01", http.StatusOK)
	details, inventory, found := strings.Cut(body, `<h2 id="item-inventory">Inventory</h2>`)
	if !found {
		t.Fatal("missing inventory section")
	}
	requireText(t, details, "Stockroom notepad", `<h2 id="item-details">Item details</h2>`,
		"<dt>Product line</dt><dd>BAS</dd>", "<dt>Class description</dt><dd>Stationery</dd>",
		"<dt>UPC</dt><dd>0012345</dd>", "<dt>Card size</dt><dd>A6</dd>",
		"<dt>Occasion</dt><dd>Birthday</dd>", "<dt>Foil</dt><dd>Gold</dd>",
		"<dt>Royalty code</dt><dd>R01</dd>", "<dt>Status</dt><dd>Carryover</dd>", "<dt>Inactive</dt><dd>Yes</dd>")
	excludeText(t, inventory, "<dt>Product line</dt>", "<dt>UPC</dt>", "<dt>Status</dt>")
	requireText(t, inventory, `<time datetime="2026-05-15">2026-05-15</time>`,
		"<dt>On hand</dt><dd>40.5</dd>", "<dt>On purchase orders</dt><dd>20</dd>",
		"<dt>On sales orders</dt><dd>7</dd>", "<dt>On backorder</dt><dd>2</dd>")
	body = getPage(t, scoped, "/items?sku=A%2FB%2B1+%232", http.StatusOK)
	requireText(t, html.UnescapeString(body), "Item A/B+1 #2", "Inventory-only item", "No invoices match this item.")
}

// testSite returns a local preview handler backed by a seeded SQLite database
// and registers database cleanup with the test.
func testSite(t *testing.T) http.Handler {
	t.Helper()
	return NewPreviewHandler(testDB(t))
}

// testDB applies the product's Goose migrations to a temporary SQLite database
// and loads the synthetic fixture. The test owns the returned database until cleanup.
func testDB(t *testing.T) *sql.DB {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fixture.sqlite")
	migrate := exec.CommandContext(t.Context(), "goose", "-dir", "../../db/migrations", "-env=none", "sqlite3", path, "up")
	if output, err := migrate.CombinedOutput(); err != nil {
		t.Fatalf("apply fixture migrations with Goose: %v\n%s", err, output)
	}
	// Enable foreign-key checks on every SQLite connection used by the tests.
	dsn := url.URL{Scheme: "file", Path: path, RawQuery: "_pragma=foreign_keys(1)"}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close test database: %v", err)
		}
	})
	if _, err := db.ExecContext(t.Context(), seedSQL); err != nil {
		t.Fatalf("seed fixture database: %v", err)
	}
	return db
}

// getPage serves an HTTP request through the report router and returns its body.
func getPage(t *testing.T, site http.Handler, target string, status int) string {
	t.Helper()
	response := httptest.NewRecorder()
	site.ServeHTTP(response, httptest.NewRequest(http.MethodGet, target, nil))
	if response.Code != status {
		t.Fatalf("GET %s: status %d, want %d; body: %s", target, response.Code, status, response.Body)
	}
	return response.Body.String()
}

// requireText checks that the page contains each expected piece of content.
func requireText(t *testing.T, body string, expected ...string) {
	t.Helper()
	for _, text := range expected {
		if !strings.Contains(body, text) {
			t.Errorf("page missing %q", text)
		}
	}
}

// excludeText checks that unrelated content or options are absent from the page.
func excludeText(t *testing.T, body string, unexpected ...string) {
	t.Helper()
	for _, text := range unexpected {
		if strings.Contains(body, text) {
			t.Errorf("page unexpectedly includes %q", text)
		}
	}
}
