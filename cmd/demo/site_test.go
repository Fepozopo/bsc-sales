package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Fepozopo/bsc-sales/internal/salesdb"
)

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
		{"one row per invoice", "/", []string{"000108", "000107", "000105", "000104", "000103", "000102", "000101", "000106"}, "$335.00"},
		{"partial bill-to name", "/?q=nIPeR", []string{"000103", "000102", "000101"}, "$193.00"},
		{"exact customer number", "/?q=00042", []string{"000103", "000102", "000101"}, "$193.00"},
		{"exact invoice number", "/?q=000101", []string{"000101"}, "$100.00"},
		{"shortened identifier", "/?q=101", nil, "$0.00"},
		{"search excludes ship-to names", "/?q=Juniper+Receiving", nil, "$0.00"},
		{"SKU includes credit and both salespeople", "/?sku=PAD-01", []string{"000105", "000104", "000103", "000101"}, "$150.00"},
		{"SKU ignores case", "/?sku=pAd-01", []string{"000105", "000104", "000103", "000101"}, "$150.00"},
		{"exact salesperson number", "/?salesperson=007", []string{"000102", "000101"}, "$118.00"},
		{"partial salesperson name", "/?salesperson=rIv", []string{"000102", "000101"}, "$118.00"},
		{"partial numeric salesperson number", "/?salesperson=07", []string{"000102", "000101"}, "$118.00"},
		{"case-insensitive rep group prefix", "/?salesperson=nw", []string{"000108", "000107", "000106"}, "$82.00"},
		{"customer and salesperson name", "/?q=00042&salesperson=chen", []string{"000103"}, "$75.00"},
		{"search with salesperson and SKU", "/?q=juniper&salesperson=riv&sku=PAD-01", []string{"000101"}, "$30.00"},
		{"inclusive date filters with SKU", "/?from=2026-05-14&to=2026-05-14&sku=PAD-01", []string{"000103"}, "$60.00"},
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
				requireText(t, body, "No invoices match", `href="/">Clear all filters and search`)
			}
		})
	}

	body := getPage(t, site, "/?q=juniper&salesperson=riv", http.StatusOK)
	requireText(t, body, `<input name="q" value="juniper"`, `<input name="salesperson" value="riv"`)

	body = getPage(t, site, "/invoices/000101?sku=PAD-01", http.StatusOK)
	requireText(t, body, "Invoice 000101", `href="/customers/00042"`, "Juniper Receiving",
		"Suite 100", "Pocket notepad", "Counter display box", "$30.00", "$70.00", "$100.00")
	getPage(t, site, "/invoices/101", http.StatusNotFound)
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
		body := getPage(t, site, "/?"+tc.query, http.StatusOK)
		requireText(t, body, "Total sales <strong>"+tc.total+"</strong>")
		if count := strings.Count(body, `href="/invoices/`); count != tc.links {
			t.Errorf("%s: rendered %d invoice links, want %d", tc.query, count, tc.links)
		}
	}

	body := getPage(t, site, "/?source=NORTH&source=DIRECT&sku=pad-01&salesperson=01", http.StatusOK)
	requireText(t, body, `name="source" value="NORTH" checked`, `name="source" value="DIRECT" checked`,
		`Matching item sales <strong>$120.00</strong>`,
		`href="/invoices/000104?source=NORTH&amp;source=DIRECT"`,
		`href="/invoices/000105?source=NORTH&amp;source=DIRECT"`)
	excludeText(t, body, `href="/invoices/000101`, `name="source" value="" checked`)

	body = getPage(t, site, "/?source=", http.StatusOK)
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
	site := testSite(t)
	for _, target := range []string{"/", "/invoices/000103"} {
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

// TestCustomerHistory covers both history sections, newest-first ordering, and
// address selection when names vary or are shared by two locations.
func TestCustomerHistory(t *testing.T) {
	site := testSite(t)
	body := getPage(t, site, "/customers/00042", http.StatusOK)
	requireText(t, body, "Juniper Paper Co.", "All ship-to addresses", "Total sales <strong>$193.00</strong>",
		`<time datetime="2026-05-14">2026-05-14</time></strong>`,
		`<option value="1">Juniper Studio — 100 Sample Avenue, Suite 100`,
		`<option value="2">Juniper Receiving — 100 Sample Avenue, Suite 200`)
	invoices, items, ok := strings.Cut(body, "<h2>Item history</h2>")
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
	requireText(t, body, `<option value="1" selected>`, `<time datetime="2026-05-09">2026-05-09</time></strong>`,
		"Total sales <strong>$118.00</strong>")
	excludeText(t, body, `href="/invoices/000103"`, "2026-05-14", "Kraft gift tag")
	invoices, items, _ = strings.Cut(body, "<h2>Item history</h2>")
	requireText(t, invoices, "Juniper Receiving", "Juniper Studio",
		`href="/invoices/000101"`, `href="/invoices/000102"`)
	requireText(t, items, "Pocket notepad", "Counter display box", "Indigo ink refill",
		`href="/invoices/000101"`, `href="/invoices/000102"`)

	body = getPage(t, site, "/customers/00042?from=2026-05-09&to=2026-05-14&address=1", http.StatusOK)
	requireText(t, body, "Total sales <strong>$18.00</strong>", `<option value="1" selected>`,
		`name="from" value="2026-05-09"`, `name="to" value="2026-05-14"`,
		`<time datetime="2026-05-09">2026-05-09</time></strong>`)
	excludeText(t, body, `href="/invoices/000101"`, `href="/invoices/000103"`, "Pocket notepad", "Kraft gift tag")
	invoices, items, _ = strings.Cut(body, "<h2>Item history</h2>")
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

// testSite returns a handler backed by a seeded SQLite database and registers
// database cleanup with the test.
func testSite(t *testing.T) http.Handler {
	t.Helper()
	db, err := openDemoDB(t.Context(), t.TempDir(), "../../db/migrations")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close test database: %v", err)
		}
	})
	return newSite(salesdb.New(db))
}

// getPage serves an HTTP request through the demo router and returns its body.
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
