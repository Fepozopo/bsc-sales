package web

import (
	"net/http"
	"strings"
	"testing"
)

// TestSalesMap checks that map circles and report panels agree on invoice counts,
// signed sales, filter-preserving links, and the national legend and off-map count.
func TestSalesMap(t *testing.T) {
	site := testSite(t)
	body := getPage(t, site, "/sales-map", http.StatusOK)
	requireText(t, body, `aria-label="View Oregon"`, `aria-label="View Alaska"`, `aria-label="View Hawaii"`,
		"No invoices</span>", "Fewer invoices", "More invoices",
		`<dt>Invoice count</dt><dd>8</dd>`, `<dt>Net sales</dt><dd>$335.00</dd>`,
		`<strong>1</strong> filtered invoice is off the map`,
		`href="/sales-map?state=OR">Oregon</a>`, `Oregon: 4 invoices, $218.00 net sales`,
		`Idaho: 2 invoices, $60.00 net sales`)
	excludeText(t, body, "ZgotmplZ", `href="/invoices/`, `class="map-dot"`)

	body = getPage(t, site, "/sales-map?state=OR", http.StatusOK)
	requireText(t, body, `<dt>Invoice count</dt><dd>4</dd>`, `<dt>Net sales</dt><dd>$218.00</dd>`,
		`aria-label="View ZIP 97201: 3 invoices"`, `aria-label="View ZIP 97401: 1 invoice"`,
		`href="/sales-map?state=OR&amp;zip=97201">97201</a>`)
	excludeText(t, body, `href="/invoices/`, "ID 83702", "Fewer invoices")

	body = getPage(t, site, "/sales-map?state=OR&zip=97201", http.StatusOK)
	requireText(t, body, `<dt>Invoice count</dt><dd>3</dd>`, `<dt>Net sales</dt><dd>$193.00</dd>`,
		`href="/invoices/000101"`, `href="/invoices/000102"`, `href="/invoices/000103"`, `href="/customers/00042"`)
	excludeText(t, body, `href="/invoices/000107"`, `href="/invoices/000108"`)
	if count := strings.Count(body, `class="map-dot"`); count != 1 {
		t.Errorf("ZIP view plotted %d circles, want just the selected ZIP", count)
	}

	body = getPage(t, site, "/sales-map?state=OR&zip=97201&salesperson=riv&from=2026-05-09&to=2026-05-14", http.StatusOK)
	requireText(t, body, `<dt>Invoice count</dt><dd>1</dd>`, `<dt>Net sales</dt><dd>$18.00</dd>`,
		`href="/invoices/000102"`, `<strong>0</strong> filtered invoices are off the map`,
		`href="/sales-map?from=2026-05-09&amp;salesperson=riv&amp;to=2026-05-14">U.S.`,
		`href="/sales-map?from=2026-05-09&amp;salesperson=riv&amp;state=OR&amp;to=2026-05-14">Oregon`)
	excludeText(t, body, `href="/invoices/000101"`, `href="/invoices/000103"`)

	body = getPage(t, site, "/sales-map?state=OR&zip=97201&salesperson=024", http.StatusOK)
	requireText(t, body, `<dt>Net sales</dt><dd>$0.00</dd>`, "No invoices match this selection",
		`<strong>1</strong> filtered invoice is off the map`)
	getPage(t, site, "/sales-map?state=VT&zip=97201", http.StatusNotFound)
	getPage(t, site, "/sales-map?state=OR&zip=00000", http.StatusNotFound)
	getPage(t, site, "/sales-map?from=2026-06-01&to=2026-05-01", http.StatusBadRequest)
}

// TestMapLocation checks coverage beyond the seed invoices, including the
// insets, and verifies that ZIP formatting and historical country gate matches.
func TestMapLocation(t *testing.T) {
	for _, tc := range []struct {
		country, state, postal, want string
	}{
		{"US", "OR", "97201-1200", "97201"},
		{"US", "VT", "054011234", "05401"},
		{"US", "VT", "05401", "05401"},
		{"US", "NY", "10001", "10001"},
		{"US", "AK", "99501", "99501"},
		{"US", "HI", "96813", "96813"},
		{"", "OR", "97201", ""},
		{"CA", "OR", "97201", ""},
		{"US", "WA", "97201", ""},
		{"US", "OR", "00000", ""},
		{"US", "OR", "97201-12A0", ""},
		{"US", "OR", "9720112A0", ""},
		{"", "OR", "972011234", ""},
	} {
		location, ok := usGeography.location(tc.country, tc.state, tc.postal)
		if ok != (tc.want != "") || location.ZIP != tc.want {
			t.Errorf("location(%q, %q, %q) = %q, %t; want %q", tc.country, tc.state, tc.postal, location.ZIP, ok, tc.want)
		}
	}
}
