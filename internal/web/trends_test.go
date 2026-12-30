package web

import (
	"context"
	"database/sql"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Fepozopo/bsc-sales/internal/access"
	"github.com/Fepozopo/bsc-sales/internal/salesdb"
)

// TestTrendYearSelection verifies calendar defaults and explicit year choices.
func TestTrendYearSelection(t *testing.T) {
	for _, tc := range []struct {
		name, query   string
		years         []int64
		year, compare int64
	}{
		{"newest and preceding", "", []int64{2028, 2027, 2026}, 2028, 2027},
		{"missing prior year", "", []int64{2028, 2026, 2024}, 2028, 2026},
		{"URL without comparison", "year=2026", []int64{2028, 2027, 2026, 2025}, 2026, 2025},
		{"URL without comparison or prior year", "year=2024", []int64{2028, 2026, 2024}, 2024, 2028},
		{"keep explicit baseline", "year=2026&compare=2028", []int64{2028, 2027, 2026, 2025}, 2026, 2028},
		{"explicit selection in either order", "year=2024&compare=2028", []int64{2028, 2026, 2024}, 2024, 2028},
	} {
		t.Run(tc.name, func(t *testing.T) {
			values, _ := url.ParseQuery(tc.query)
			year, compare, err := selectTrendYears(tc.years, values)
			if err != nil || year != tc.year || compare != tc.compare {
				t.Fatalf("years %v with %q: got (%d, %d, %v), want (%d, %d, nil)",
					tc.years, tc.query, year, compare, err, tc.year, tc.compare)
			}
		})
	}
}

// TestTrendBarDirection checks that the comparison is left of the sales year
// and that the same zero line is used for gains and losses.
func TestTrendBarDirection(t *testing.T) {
	page := trendsPage{Year: 2026, Compare: 2028, Periods: [2]trendPeriod{
		{Through: time.Date(2028, time.December, 31, 0, 0, 0, 0, time.UTC)},
		{Through: time.Date(2026, time.December, 31, 0, 0, 0, 0, time.UTC)},
	}}
	err := page.setMonthlySales([]salesdb.ListMonthlySalesRow{
		{InvoiceYear: 2028, InvoiceMonth: 1, NetSales: 100},
		{InvoiceYear: 2026, InvoiceMonth: 1, NetSales: -100},
	})
	if err != nil {
		t.Fatal(err)
	}
	positive, negative := page.Months[0].Values[0], page.Months[0].Values[1]
	if positive.X >= negative.X || positive.Y >= page.ZeroY || positive.Y+positive.Height != page.ZeroY ||
		negative.Y != page.ZeroY || negative.Height <= 0 {
		t.Fatalf("zero line %f: got positive bar %+v and negative bar %+v", page.ZeroY, positive, negative)
	}
}

// TestSalesTrends compares rendered months and totals with invoice reports and
// verifies that bookmarked dates and sources still enforce the account grant.
func TestSalesTrends(t *testing.T) {
	db := testDB(t)
	if _, err := db.ExecContext(t.Context(), `
		INSERT INTO orders (order_id, invoice_no, invoice_date, customer_no, bill_to_name, salesperson_no,
		                    ship_to_address_id, ship_to_name, document_type, erp_invoice_type, invoice_total)
		VALUES (21, 'T021', '2028-01-02', '00042', 'Juniper Paper Co.', '007', 1, '', 'purchase', 'IN', 6000),
		       (22, 'T022', '2028-02-29', '00042', 'Juniper Paper Co.', '007', 1, '', NULL, 'DM', 1000),
		       (23, 'T023', '2028-02-29', '00042', 'Juniper Paper Co.', '007', 1, '', NULL, 'AD', -2000),
		       (24, 'T024', '2028-03-01', '00042', 'Juniper Paper Co.', '007', 1, '', 'purchase', 'IN', 77700),
		       (25, 'T025', '2026-02-28', '00042', 'Juniper Paper Co.', '007', 1, '', 'purchase', 'IN', 4000),
		       (26, 'T026', '2026-03-01', '00042', 'Juniper Paper Co.', '007', 1, '', 'purchase', 'IN', 88800),
		       (27, 'T027', '2027-02-03', '00042', 'Juniper Paper Co.', '007', 1, '', 'purchase', 'IN', 99900),
		       (28, 'T028', '2029-01-01', '00042', 'Juniper Paper Co.', '007', 1, '', 'purchase', 'IN', 123400);
		INSERT INTO order_sales_sources VALUES
		       (21, 'NORTH'), (21, 'DIRECT'), (22, 'DIRECT'), (23, 'NORTH'), (24, 'NORTH'),
		       (25, 'NORTH'), (26, 'NORTH'), (27, 'PRIVATE'), (28, 'NORTH');
	`); err != nil {
		t.Fatal(err)
	}
	reports := NewHandler(db, HotSheetCache{})
	account := access.Account{Scope: access.SalesScope{Sources: []string{"NORTH", "DIRECT", ""}}}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reports.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), reportAccountKey{}, account)))
	})

	const path = "/sales-trends?year=2028&compare=2026"
	const sources = "&source=NORTH&source=DIRECT"
	unconfirmed := getPage(t, handler, path+sources, http.StatusOK)
	requireText(t, unconfirmed, "Invoice coverage hasn’t been confirmed yet")
	excludeText(t, unconfirmed, "assumed through", "<h2>Monthly net sales</h2>")

	recordFixtureCoverage(t, db, "2026-12-31")
	getPage(t, handler, path+sources, http.StatusBadRequest)
	full := getPage(t, handler, "/sales-trends?year=2026&compare=2024", http.StatusOK)
	requireText(t, full, "Invoice data through: <strong>Dec 31, 2026</strong>", "<h2>Full calendar years</h2>")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/sales-trends?source=NORTH", nil))
	if location := recorder.Header().Get("Location"); recorder.Code != http.StatusFound ||
		location != "/sales-trends?compare=2024&source=NORTH&year=2026" {
		t.Fatalf("default within coverage: got status %d and location %q", recorder.Code, location)
	}

	recordFixtureCoverage(t, db, "2028-02-15")
	partial := getPage(t, handler, path+sources, http.StatusOK)
	requireText(t, partial, "Invoice data through: <strong>Feb 15, 2028</strong>", "<h2>Year to date</h2>",
		`datetime="2028-02-15"`, `datetime="2026-02-15"`, "<dd>$60.00</dd>", "Partial")
	excludeText(t, partial, "$777.00", "$40.00", "assumed")

	recordFixtureCoverage(t, db, "2028-02-29")
	body := html.UnescapeString(getPage(t, handler, path+sources, http.StatusOK))
	requireText(t, body, "Invoice data through: <strong>Feb 29, 2028</strong>",
		"<h2>Year to date</h2>", `datetime="2028-02-29"`, `datetime="2026-02-28"`,
		"<dd>$50.00</dd>", "<dd>$40.00</dd>", "<dd>+$10.00 <small>(+25.0%)</small></dd>",
		`<option value="2028" selected>2028</option>`, `<option value="2026" selected>2026</option>`)
	excludeText(t, body, "2027", "2029", "PRIVATE", "$777.00", "$888.00", "Partial")
	for _, pair := range [][2]string{
		{`name="compare"`, `name="year"`},
		{`datetime="2026-02-28"`, `datetime="2028-02-29"`},
		{`class="trends-comparison">2026`, `class="trends-primary">2028`},
		{`class="number">2026</th>`, `class="number">2028</th>`},
	} {
		if first, second := strings.Index(body, pair[0]), strings.Index(body, pair[1]); first < 0 || second <= first {
			t.Errorf("expected %q before %q", pair[0], pair[1])
		}
	}
	wantMonths := map[string][]string{
		"January":  {"$0.00", "$60.00", "+$60.00"},
		"February": {"$40.00", "-$10.00", "-$50.00 <small>(-125.0%)</small>"},
		"March":    {"", "", ""},
	}
	for month, cells := range wantMonths {
		requireText(t, strings.Join(strings.Fields(body), " "),
			`<th scope="row">`+month+`</th> <td class="number">`+strings.Join(cells, `</td> <td class="number">`)+`</td>`)
	}
	for _, tc := range []struct{ from, through, total string }{
		{"2028-01-01", "2028-02-29", "$50.00"}, {"2026-01-01", "2026-02-28", "$40.00"},
	} {
		requireText(t, getPage(t, handler, "/invoices?from="+tc.from+"&to="+tc.through+sources, http.StatusOK),
			"Total sales <strong>"+tc.total+"</strong>")
	}

	body = getPage(t, handler, "/sales-trends?compare=2028&year=2026"+sources, http.StatusOK)
	requireText(t, strings.Join(strings.Fields(body), " "),
		`class="number">2028</th> <th scope="col" class="number">2026</th>`,
		`<th scope="row">January</th> <td class="number">$60.00</td> <td class="number">$0.00</td> <td class="number">-$60.00 <small>(-100.0%)</small></td>`,
		`<th scope="row">February</th> <td class="number">-$10.00</td> <td class="number">$40.00</td> <td class="number">+$50.00</td>`)

	body = getPage(t, handler, path+"&source=PRIVATE", http.StatusOK)
	requireText(t, body, "<dd>$0.00</dd>")
	excludeText(t, body, "$999.00", "$60.00", "%)</small>")
	getPage(t, handler, "/sales-trends?year=2027&compare=2026&source=PRIVATE", http.StatusBadRequest)
	getPage(t, handler, "/sales-trends?year=2029&compare=2026", http.StatusBadRequest)
	getPage(t, handler, "/sales-trends?year=2026&compare=2026", http.StatusBadRequest)
	getPage(t, handler, "/sales-trends?year=abc&compare=2026", http.StatusBadRequest)

	body = getPage(t, handler, "/sales-trends?year=2026&compare=2024", http.StatusOK)
	requireText(t, body, "<h2>Full calendar years</h2>", `datetime="2026-12-31"`, `datetime="2024-12-31"`,
		"<dd>$1,218.00</dd>", "<dd>$45.00</dd>")

}

// recordFixtureCoverage adds a successful import assertion for report fixtures.
func recordFixtureCoverage(t *testing.T, db *sql.DB, date string) {
	t.Helper()
	if _, err := db.ExecContext(t.Context(), `
		INSERT INTO import_batches (operator, started_at, completed_at, sources, status,
		                            new_invoices, unchanged_invoices, conflicting_invoices, complete_through)
		VALUES ('fixture', 'start', 'end', '[]', 'committed', 0, 0, 0, ?)
	`, date); err != nil {
		t.Fatal(err)
	}
}
