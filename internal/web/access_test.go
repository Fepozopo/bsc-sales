package web

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/Fepozopo/bsc-sales/internal/access"
)

// TestReportAccess checks scope at each reporting entry point using real sessions
// for two approved accounts, including a grant change during an existing session.
func TestReportAccess(t *testing.T) {
	ctx := t.Context()
	db := testDB(t)
	recordFixtureCoverage(t, db, "2026-12-31")
	// A held document shares an invoice number and address with a visible order.
	if _, err := db.ExecContext(ctx, `
INSERT INTO orders (invoice_no, erp_invoice_type, invoice_date, customer_no, bill_to_name,
                    salesperson_no, ship_to_address_id, ship_to_name, invoice_total)
VALUES ('000101', 'CM', '2026-11-01', '00042', 'Review-only customer name',
        '007', 1, 'Review-only address alias', -9900);`); err != nil {
		t.Fatal(err)
	}
	store, err := access.Open(ctx, filepath.Join(t.TempDir(), "access.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})

	const northEmail = "north@example.com"
	tokens := make(map[string]string)
	for _, email := range []string{northEmail, "direct@example.com"} {
		if err := store.SetApproval(ctx, email, email, true); err != nil {
			t.Fatal(err)
		}
		token, err := store.CreateSession(ctx, email, email, false, time.Now().Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		tokens[email] = token
	}
	north, direct := tokens[northEmail], tokens["direct@example.com"]
	grant := func(email string, scope access.SalesScope) {
		t.Helper()
		if err := store.SetSalesScope(ctx, email, scope); err != nil {
			t.Fatal(err)
		}
	}
	grant("direct@example.com", access.SalesScope{Sources: []string{"DIRECT", ""}})
	handler := (googleSignIn{store: store}).routes(NewHandler(db))
	get := func(token, path string, status int) string {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.AddCookie(&http.Cookie{Name: sessionCookie, Value: token})
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s: got status %d, want %d", path, w.Code, status)
		}
		if status == http.StatusSeeOther && w.Header().Get("Location") != "/login" {
			t.Fatalf("%s: redirected to %q, want /login", path, w.Header().Get("Location"))
		}
		return w.Body.String()
	}

	get("unapproved", "/invoices/000101", http.StatusSeeOther)
	get("unapproved", "/sales-trends?year=2026&compare=2024", http.StatusSeeOther)
	requireText(t, get(north, "/sales-trends?year=2026&compare=2024", http.StatusOK), "isn’t enough sales history")
	body := get(north, "/invoices?source=NORTH", http.StatusOK)
	requireText(t, body, `Total sales <strong>$0.00</strong>`)
	excludeText(t, body, `name="source"`, "Juniper Paper Co.")
	get(north, "/invoices/000101", http.StatusNotFound)
	grant(northEmail, access.SalesScope{Sources: []string{"NORTH"}})
	body = get(north, "/sales-trends?year=2026&compare=2024&source=", http.StatusOK)
	requireText(t, body, "isn’t enough sales history")
	excludeText(t, body, `<option value="2024">`)

	directOption := `name="source" value="DIRECT"`
	northOption := `name="source" value="NORTH"`
	blankOption := `name="source" value=""`
	body = get(north, "/invoices", http.StatusOK)
	requireText(t, body, northOption, `Total sales <strong>$178.00</strong>`, "/invoices/000101", "/invoices/000104", "/invoices/000105")
	excludeText(t, body, directOption, blankOption, "/invoices/000103", "/invoices/000106", "Review-only")
	body = get(direct, "/invoices", http.StatusOK)
	requireText(t, body, directOption, blankOption, `Total sales <strong>$217.00</strong>`, "/invoices/000103", "/invoices/000104", "/invoices/000105")
	excludeText(t, body, northOption, "/invoices/000101")
	body = get(north, "/invoices?source=DIRECT&source=", http.StatusOK)
	requireText(t, body, `Total sales <strong>$0.00</strong>`)
	excludeText(t, body, `href="/invoices/`)
	requireText(t, get(north, "/invoices?source=DIRECT&source=NORTH&sku=pad-01", http.StatusOK),
		`Matching item sales <strong>$90.00</strong>`)

	for _, path := range []string{
		"/invoices/000103?source=DIRECT", "/invoices/000104?source=DIRECT",
		"/customers/00063?source=", "/customers/00042?address=2", "/salespeople/NW024",
	} {
		get(north, path, http.StatusNotFound)
	}
	get(direct, "/invoices/000101?source=NORTH", http.StatusNotFound)
	get(direct, "/salespeople/007", http.StatusNotFound)
	requireText(t, get(direct, "/invoices/000106?source=", http.StatusOK), "Blue Finch Supply", "Desk ruler")
	requireText(t, get(north, "/invoices/000101", http.StatusOK), "Counter display box", "$100.00")
	requireText(t, get(direct, "/invoices/000105", http.StatusOK), "Pocket notepad", "-$20.00")
	requireText(t, get(north, "/salespeople/012", http.StatusOK), `Total sales <strong>$60.00</strong>`)
	requireText(t, get(north, "/salespeople/012?source=DIRECT", http.StatusOK), `Total sales <strong>$0.00</strong>`)

	body = get(north, "/customers/00042", http.StatusOK)
	requireText(t, body, "Juniper Paper Co.", `Total sales <strong>$118.00</strong>`, `<time datetime="2026-05-09">`, "Indigo ink refill")
	excludeText(t, body, "Kraft gift tag", "Suite 200", "Review-only")
	body = get(north, "/customers/00042?address_q=Review-only+address+alias", http.StatusOK)
	requireText(t, body, `Total sales <strong>$0.00</strong>`, "No invoices match", "No items match")
	requireText(t, get(direct, "/customers/00042?address_q=Suite+200", http.StatusOK), `Total sales <strong>$75.00</strong>`, "Kraft gift tag")

	body = get(north, "/inactive-customers?cutoff=2026-05-09", http.StatusOK)
	requireText(t, body, `href="/invoices/000102"`)
	excludeText(t, body, "Blue Finch Supply", `href="/invoices/000103"`)
	excludeText(t, get(direct, "/inactive-customers?cutoff=2026-05-09", http.StatusOK), "Juniper Paper Co.")

	for _, tc := range []struct{ token, query, count, sales string }{
		{north, "", "4", "$178.00"},
		{north, "?state=OR", "2", "$118.00"},
		{north, "?state=OR&zip=97201", "2", "$118.00"},
		{north, "?state=OR&zip=97201&source=DIRECT", "0", "$0.00"},
		{direct, "?state=OR&zip=97201", "1", "$75.00"},
	} {
		body := get(tc.token, "/sales-map"+tc.query, http.StatusOK)
		requireText(t, body, "<dt>Invoice count</dt><dd>"+tc.count+"</dd>", "<dt>Net sales</dt><dd>"+tc.sales+"</dd>")
	}
	body = get(north, "/sales-map?state=OR&zip=97201", http.StatusOK)
	requireText(t, body, `href="/invoices/000101"`)
	excludeText(t, body, "/invoices/000103")
	requireText(t, get(direct, "/sales-map", http.StatusOK), `<strong>1</strong> filtered invoice is off the map`)

	grant(northEmail, access.SalesScope{Sources: []string{"NORTH", "DIRECT"}})
	requireText(t, get(north, "/invoices", http.StatusOK), `Total sales <strong>$278.00</strong>`)
	grant(northEmail, access.SalesScope{All: true})
	requireText(t, get(north, "/invoices", http.StatusOK), `Total sales <strong>$335.00</strong>`, blankOption)
	get(north, "/invoices/000101/CM", http.StatusNotFound)
	grant(northEmail, access.SalesScope{})
	get(north, "/invoices/000101", http.StatusNotFound)
}
