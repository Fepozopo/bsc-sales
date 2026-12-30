// Package web serves the sales explorer from the supplied reporting queries.
package web

import (
	"bytes"
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Fepozopo/bsc-sales/internal/access"
	"github.com/Fepozopo/bsc-sales/internal/salesdb"
)

//go:embed templates/*.html style.css hot-sheet.js sales-trends.js mapdata/us.json
var assets embed.FS

var templates = template.Must(template.New("").Funcs(template.FuncMap{
	"money":      money,
	"groupedInt": groupedInt,
	"unitPrice":  unitPrice,
	"pathEscape": url.PathEscape,
	"quantity":   quantity,
}).ParseFS(assets, "templates/*.html"))

// site serves reports from SQLite and shares the Hot Sheet cache and download limits across requests.
type site struct {
	db                   *sql.DB
	queries              *salesdb.Queries
	hotSheetCache        HotSheetCache
	hotSheetRequests     chan struct{}
	hotSheetDownloadSlot chan struct{}
}

// headerData holds the title, navigation state, and signed-in account for a page.
type headerData struct {
	Title         string
	Sources       sourceSelection
	Section       string
	SignedInEmail string
}

// pageHeader builds the shared navigation for the requested section and account.
func pageHeader(r *http.Request, title, section string, sources sourceSelection) headerData {
	return headerData{Title: title, Sources: sources, Section: section, SignedInEmail: reportAccount(r).Email}
}

// invoiceListPage holds invoice results for the explorer or a single salesperson.
type invoiceListPage struct {
	Header      headerData
	Filters     salesdb.ListInvoicesParams
	Sources     sourceFilter
	Salesperson salesdb.Salesperson
	Results     invoiceResults
}

// invoiceResults holds a page of invoice rows, totals across all matches,
// and the active filters that affect labels and links in the results table.
type invoiceResults struct {
	Invoices          []salesdb.ListInvoicesRow
	SalesTotal        int64
	Pager             reportPage
	Sources           sourceSelection
	MatchingItem      bool
	SingleSalesperson bool
}

// invoicePage holds the complete invoice and the source selection for its links.
type invoicePage struct {
	Header  headerData
	Invoice salesdb.FindInvoiceDocumentsRow
	Lines   []salesdb.ListInvoiceLinesRow
	Sources sourceFilter
}

// dateRange holds optional, inclusive invoice dates in YYYY-MM-DD format.
type dateRange struct {
	DateFrom string
	DateTo   string
}

// customerPage holds a customer's filters, paged histories, and full filtered summary.
type customerPage struct {
	Header          headerData
	Customer        salesdb.GetCustomerRow
	AddressSearch   string
	ActiveAddress   salesdb.GetCustomerAddressRow
	AllAddressesURL string
	SKU             string
	ClearSKUURL     string
	Dates           dateRange
	Sources         sourceFilter
	ClearDatesURL   string
	Invoices        []salesdb.ListCustomerInvoicesRow
	Items           []salesdb.ListCustomerItemsRow
	Summary         salesdb.GetCustomerHistorySummaryRow
	InvoicePager    reportPage
	ItemPager       reportPage
}

// inactiveCustomersPage holds the cutoff, active source filter, and one page of matching customers.
type inactiveCustomersPage struct {
	Header    headerData
	Cutoff    string
	Sources   sourceFilter
	Customers []salesdb.ListInactiveCustomersRow
	Pager     reportPage
}

// NewHandler serves assets and reports from db using the grant attached by sign-in
// middleware. Hot Sheet downloads share one slot and use cache if its directory is set.
func NewHandler(db *sql.DB, cache HotSheetCache) http.Handler {
	s := site{
		db:                   db,
		queries:              salesdb.New(db),
		hotSheetCache:        cache,
		hotSheetRequests:     make(chan struct{}, hotSheetRequestLimit),
		hotSheetDownloadSlot: make(chan struct{}, 1),
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", home)
	mux.HandleFunc("GET /invoices", s.listInvoices)
	mux.HandleFunc("GET /invoices/{invoice}", s.invoice)
	mux.HandleFunc("GET /invoices/{invoice}/{type}", s.invoice)
	mux.HandleFunc("GET /salespeople/{salesperson}", s.salesperson)
	mux.HandleFunc("GET /customers/{customer}", s.customer)
	mux.HandleFunc("GET /items", s.item)
	mux.HandleFunc("GET /inactive-customers", s.inactiveCustomers)
	mux.HandleFunc("GET /sales-map", s.salesMap)
	mux.HandleFunc("GET /hot-sheet", s.hotSheet)
	mux.HandleFunc(hotSheetDownloadRoute, s.downloadHotSheet)
	mux.HandleFunc("GET /hot-sheet.js", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFileFS(w, r, assets, "hot-sheet.js")
	})
	mux.HandleFunc("GET /sales-trends", s.salesTrends)
	mux.HandleFunc("GET /sales-trends.js", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFileFS(w, r, assets, "sales-trends.js")
	})
	mux.HandleFunc("GET /style.css", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFileFS(w, r, assets, "style.css")
	})
	return mux
}

// NewPreviewHandler serves all reportable sources from db without sign-in.
// Use it only for the server's explicit loopback preview.
func NewPreviewHandler(db *sql.DB) http.Handler {
	reports := NewHandler(db, HotSheetCache{})
	preview := access.Account{Scope: access.SalesScope{All: true}}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		serveAccountReports(w, r, reports, preview)
	})
}

// serveAccountReports passes the grant to the report mux and copies its matched
// pattern back to the original request for the outer request logger.
func serveAccountReports(w http.ResponseWriter, r *http.Request, reports http.Handler, account access.Account) {
	reportRequest := r.WithContext(context.WithValue(r.Context(), reportAccountKey{}, account))
	reportRequest.Pattern = ""
	defer func() { r.Pattern = reportRequest.Pattern }()
	reports.ServeHTTP(w, reportRequest)
}

// home renders the landing page and redirects bookmarked invoice queries to the explorer.
func home(w http.ResponseWriter, r *http.Request) {
	if r.URL.RawQuery != "" {
		http.Redirect(w, r, "/invoices?"+r.URL.RawQuery, http.StatusFound)
		return
	}
	render(w, "home.html", pageHeader(r, "Home", "home", nil))
}

// listInvoices validates the explorer filters and renders the matching invoices.
func (s site) listInvoices(w http.ResponseWriter, r *http.Request) {
	values := r.URL.Query()
	dates, err := parseDateRange(values)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	filters := salesdb.ListInvoicesParams{
		Search:      strings.TrimSpace(values.Get("q")),
		DateFrom:    dates.DateFrom,
		DateTo:      dates.DateTo,
		Salesperson: strings.TrimSpace(values.Get("salesperson")),
		Sku:         strings.TrimSpace(values.Get("sku")),
	}
	s.showInvoices(w, r, "Invoices", invoiceListPage{Filters: filters})
}

// parseDateRange validates the optional from and to query parameters for invoice filters.
func parseDateRange(values url.Values) (dateRange, error) {
	dates := dateRange{DateFrom: values.Get("from"), DateTo: values.Get("to")}
	for _, date := range []string{dates.DateFrom, dates.DateTo} {
		if date != "" {
			if _, err := time.Parse(time.DateOnly, date); err != nil {
				return dateRange{}, errors.New("enter dates in YYYY-MM-DD format")
			}
		}
	}
	if dates.DateFrom != "" && dates.DateTo != "" && dates.DateFrom > dates.DateTo {
		return dateRange{}, errors.New("the start date must be on or before the end date")
	}
	return dates, nil
}

// salesperson shows the exact salesperson's invoice history with optional date
// and sales-source filters. The account must have a visible invoice for that salesperson.
func (s site) salesperson(w http.ResponseWriter, r *http.Request) {
	rep, err := s.queries.GetSalesperson(r.Context(), salesdb.GetSalespersonParams{
		SalespersonNo: r.PathValue("salesperson"), SalesSources: salesSourcesParam(r, nil),
	})
	if errors.Is(err, sql.ErrNoRows) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		serverError(w, "get_salesperson", err)
		return
	}
	dates, err := parseDateRange(r.URL.Query())
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	s.showInvoices(w, r, rep.Name, invoiceListPage{
		Salesperson: rep,
		Filters: salesdb.ListInvoicesParams{
			SalespersonNo: rep.SalespersonNo, DateFrom: dates.DateFrom, DateTo: dates.DateTo,
		},
	})
}

// showInvoices renders a titled page of invoices with totals for all matches
// under the active filters.
func (s site) showInvoices(w http.ResponseWriter, r *http.Request, title string, page invoiceListPage) {
	sources, ok := s.reportSources(w, r)
	if !ok {
		return
	}
	page.Header = pageHeader(r, title, "invoices", sources.Selected)
	page.Sources = sources
	page.Results, ok = s.loadInvoiceResults(w, r, reportNavigation, sources.Selected, page.Filters)
	if !ok {
		return
	}
	render(w, "invoices.html", page)
}

// loadInvoiceResults applies the request's source grants and pager to the
// invoice filters. It returns false after responding to an error or stale page.
func (s site) loadInvoiceResults(w http.ResponseWriter, r *http.Request, nav pageNavigation, selected sourceSelection, filters salesdb.ListInvoicesParams) (invoiceResults, bool) {
	offset, ok := nav.offset(w, r)
	if !ok {
		return invoiceResults{}, false
	}
	filters.SalesSources = salesSourcesParam(r, selected)
	filters.PageSize = reportPageSize
	filters.PageOffset = offset
	invoices, err := s.queries.ListInvoices(r.Context(), filters)
	if err != nil {
		serverError(w, "list_invoices", err)
		return invoiceResults{}, false
	}
	results := invoiceResults{
		Invoices: invoices, Sources: selected,
		MatchingItem: filters.Sku != "", SingleSalesperson: filters.SalespersonNo != "",
	}
	if len(invoices) > 0 {
		results.Pager = nav.paginate(r, offset, invoices[0].MatchCount)
		results.SalesTotal = invoices[0].MatchSales
	} else if offset > 0 {
		http.Redirect(w, r, nav.url(r, 1), http.StatusFound)
		return invoiceResults{}, false
	}
	return results, true
}

// inactiveCustomers renders one page of customers whose latest purchase in the
// selected sales sources meets the cutoff, with the total across all pages.
func (s site) inactiveCustomers(w http.ResponseWriter, r *http.Request) {
	offset, ok := reportNavigation.offset(w, r)
	if !ok {
		return
	}
	cutoff := r.URL.Query().Get("cutoff")
	if cutoff == "" {
		today := time.Now()
		lastYear := today.AddDate(-1, 0, 0)
		// Use February 28 when February 29 has no counterpart last year.
		if lastYear.Month() != today.Month() {
			lastYear = lastYear.AddDate(0, 0, -1)
		}
		cutoff = lastYear.Format(time.DateOnly)
	} else if _, err := time.Parse(time.DateOnly, cutoff); err != nil {
		http.Error(w, "Enter a cutoff date in YYYY-MM-DD format.", http.StatusBadRequest)
		return
	}
	sources, ok := s.reportSources(w, r)
	if !ok {
		return
	}
	customers, err := s.queries.ListInactiveCustomers(r.Context(), salesdb.ListInactiveCustomersParams{
		Cutoff: cutoff, SalesSources: salesSourcesParam(r, sources.Selected),
		PageSize: reportPageSize, PageOffset: offset,
	})
	if err != nil {
		serverError(w, "list_inactive_customers", err)
		return
	}
	var pager reportPage
	if len(customers) > 0 {
		pager = reportNavigation.paginate(r, offset, customers[0].MatchCount)
	} else if offset > 0 {
		http.Redirect(w, r, reportNavigation.url(r, 1), http.StatusFound)
		return
	}
	render(w, "inactive-customers.html", inactiveCustomersPage{
		Header: pageHeader(r, "Inactive customers", "inactive-customers", sources.Selected),
		Cutoff: cutoff, Sources: sources, Customers: customers, Pager: pager,
	})
}

// invoice loads the requested document and all of its lines within the permitted
// selection. If an old number-only URL matches multiple visible types, it opens the search
// results so the user can choose the intended document.
func (s site) invoice(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	selected := sourceSelection(r.URL.Query()["source"])
	allowedSources := salesSourcesParam(r, selected)
	number := r.PathValue("invoice")
	// Read the header and lines against the same reporting scopes during an import.
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		serverError(w, "begin_invoice_read", err)
		return
	}
	defer func() {
		if err := tx.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
			recordRequestError(w, "rollback_invoice_read", err)
		}
	}()
	queries := s.queries.WithTx(tx)
	documents, err := queries.FindInvoiceDocuments(ctx, salesdb.FindInvoiceDocumentsParams{
		InvoiceNo: number, ErpInvoiceType: r.PathValue("type"), SalesSources: allowedSources,
	})
	if err != nil {
		serverError(w, "find_invoice_documents", err)
		return
	}
	switch len(documents) {
	case 0:
		http.NotFound(w, r)
		return
	case 2:
		values := url.Values{"q": {number}, "source": selected}
		http.Redirect(w, r, "/invoices?"+values.Encode(), http.StatusFound)
		return
	}
	invoice := documents[0]
	lines, err := queries.ListInvoiceLines(ctx, salesdb.ListInvoiceLinesParams{
		OrderID: invoice.OrderID, SalesSources: allowedSources,
	})
	if err != nil {
		serverError(w, "list_invoice_lines", err)
		return
	}
	if err := tx.Commit(); err != nil {
		serverError(w, "commit_invoice_read", err)
		return
	}
	render(w, "invoice.html", invoicePage{
		Header:  pageHeader(r, "Invoice "+invoice.InvoiceNo, "invoices", selected),
		Invoice: invoice, Lines: lines,
		Sources: sourceFilter{Selected: selected},
	})
}

// customer renders independently paged invoice and item histories and their
// full summary under the permitted source selection, address, dates, and SKU.
func (s site) customer(w http.ResponseWriter, r *http.Request) {
	invoiceOffset, ok := invoiceNavigation.offset(w, r)
	if !ok {
		return
	}
	itemOffset, ok := itemNavigation.offset(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	customerNo := r.PathValue("customer")
	accountSources := salesSourcesParam(r, nil)
	values := r.URL.Query()
	sku := strings.TrimSpace(values.Get("sku"))
	dates, err := parseDateRange(values)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var addressID int64
	addressSearch := strings.TrimSpace(values.Get("address_q"))
	if selection := values.Get("address"); addressSearch == "" && selection != "" {
		addressID, err = strconv.ParseInt(selection, 10, 64)
		if err != nil || addressID <= 0 {
			http.NotFound(w, r)
			return
		}
	}

	sources, ok := s.reportSources(w, r)
	if !ok {
		return
	}
	allowedSources := salesSourcesParam(r, sources.Selected)

	// Read identity, match addresses, and load both histories from one import snapshot.
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		serverError(w, "begin_customer_read", err)
		return
	}
	defer func() {
		if err := tx.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
			recordRequestError(w, "rollback_customer_read", err)
		}
	}()
	queries := s.queries.WithTx(tx)
	customer, err := queries.GetCustomer(ctx, salesdb.GetCustomerParams{
		CustomerNo: customerNo, SalesSources: accountSources,
	})
	if errors.Is(err, sql.ErrNoRows) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		serverError(w, "get_customer", err)
		return
	}
	var active salesdb.GetCustomerAddressRow
	var matchingIDs []int64
	if addressID != 0 {
		active, err = queries.GetCustomerAddress(ctx, salesdb.GetCustomerAddressParams{
			CustomerNo: customerNo, AddressID: addressID, SalesSources: accountSources,
		})
		if errors.Is(err, sql.ErrNoRows) {
			http.NotFound(w, r)
			return
		}
		if err != nil {
			serverError(w, "get_customer_address", err)
			return
		}
		matchingIDs = []int64{addressID}
	} else if addressSearch != "" {
		matchingIDs, err = queries.SearchCustomerAddressIDs(ctx, salesdb.SearchCustomerAddressIDsParams{
			CustomerNo: customerNo, AddressSearch: addressSearch, SalesSources: allowedSources,
		})
		if err != nil {
			serverError(w, "search_customer_addresses", err)
			return
		}
	}

	var addressIDs string
	switch {
	case len(matchingIDs) > 0:
		encoded, _ := json.Marshal(matchingIDs) // Integer slices always encode.
		addressIDs = string(encoded)
	case addressSearch != "":
		addressIDs = "[]" // An empty match set must not turn off the address filter.
	}
	summary, err := queries.GetCustomerHistorySummary(ctx, salesdb.GetCustomerHistorySummaryParams{
		CustomerNo: customerNo, AddressIds: addressIDs, DateFrom: dates.DateFrom, DateTo: dates.DateTo,
		Sku: sku, SalesSources: allowedSources,
	})
	if err != nil {
		serverError(w, "get_customer_history_summary", err)
		return
	}
	invoicePageMissing := invoiceOffset > 0 && invoiceOffset >= summary.InvoiceCount
	itemPageMissing := itemOffset > 0 && itemOffset >= summary.ItemCount
	if invoicePageMissing || itemPageMissing {
		if invoicePageMissing {
			values.Del(invoiceNavigation.param)
		}
		if itemPageMissing {
			values.Del(itemNavigation.param)
		}
		location := url.URL{Path: r.URL.Path, RawPath: r.URL.RawPath, RawQuery: values.Encode()}
		http.Redirect(w, r, location.String(), http.StatusFound)
		return
	}
	invoices, err := queries.ListCustomerInvoices(ctx, salesdb.ListCustomerInvoicesParams{
		CustomerNo: customerNo, AddressIds: addressIDs, DateFrom: dates.DateFrom, DateTo: dates.DateTo,
		Sku: sku, SalesSources: allowedSources, PageSize: reportPageSize, PageOffset: invoiceOffset,
	})
	if err != nil {
		serverError(w, "list_customer_invoices", err)
		return
	}
	items, err := queries.ListCustomerItems(ctx, salesdb.ListCustomerItemsParams{
		CustomerNo: customerNo, AddressIds: addressIDs, DateFrom: dates.DateFrom, DateTo: dates.DateTo,
		Sku: sku, SalesSources: allowedSources, PageSize: reportPageSize, PageOffset: itemOffset,
	})
	if err != nil {
		serverError(w, "list_customer_items", err)
		return
	}
	if err := tx.Commit(); err != nil {
		serverError(w, "commit_customer_read", err)
		return
	}
	filterValues := url.Values{"source": sources.Selected}
	if addressID != 0 {
		filterValues.Set("address", strconv.FormatInt(addressID, 10))
	}
	if addressSearch != "" {
		filterValues.Set("address_q", addressSearch)
	}
	if sku != "" {
		filterValues.Set("sku", sku)
	}
	customerURL := url.URL{Path: r.URL.Path, RawPath: r.URL.RawPath, RawQuery: filterValues.Encode()}
	clearDatesURL := customerURL.String()
	if dates.DateFrom != "" {
		filterValues.Set("from", dates.DateFrom)
	}
	if dates.DateTo != "" {
		filterValues.Set("to", dates.DateTo)
	}
	filterValues.Del("sku")
	customerURL.RawQuery = filterValues.Encode()
	clearSKUURL := customerURL.String()
	if sku != "" {
		filterValues.Set("sku", sku)
	}
	filterValues.Del("address")
	filterValues.Del("address_q")
	customerURL.RawQuery = filterValues.Encode()

	render(w, "customer.html", customerPage{
		Header:   pageHeader(r, customer.BillToName, "invoices", sources.Selected),
		Customer: customer, ActiveAddress: active,
		AddressSearch: addressSearch, AllAddressesURL: customerURL.String(),
		SKU: sku, ClearSKUURL: clearSKUURL,
		Dates: dates, Sources: sources, ClearDatesURL: clearDatesURL,
		Invoices: invoices, Items: items, Summary: summary,
		InvoicePager: invoiceNavigation.paginate(r, invoiceOffset, summary.InvoiceCount),
		ItemPager:    itemNavigation.paginate(r, itemOffset, summary.ItemCount),
	})
}

// render buffers the named template with its data so template errors can return
// a clean HTTP 500. The request logger observes errors writing the buffered body.
func render(w http.ResponseWriter, name string, data any) {
	var body bytes.Buffer
	if err := templates.ExecuteTemplate(&body, name, data); err != nil {
		serverError(w, "render_"+name, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = body.WriteTo(w)
}

// serverError records a failed operation and serves a generic response.
func serverError(w http.ResponseWriter, operation string, err error) {
	recordRequestError(w, operation, err)
	http.Error(w, "Unable to load this page.", http.StatusInternalServerError)
}

// groupedInt formats a signed integer with comma-separated groups of three.
func groupedInt(value int64) string {
	digits := strconv.FormatInt(value, 10)
	sign := ""
	if strings.HasPrefix(digits, "-") {
		sign, digits = "-", digits[1:]
	}
	if len(digits) <= 3 {
		return sign + digits
	}
	var result strings.Builder
	first := (len(digits)-1)%3 + 1
	result.WriteString(sign)
	result.WriteString(digits[:first])
	for i := first; i < len(digits); i += 3 {
		result.WriteByte(',')
		result.WriteString(digits[i : i+3])
	}
	return result.String()
}

// money formats signed USD cents with group separators without using floating point.
func money(cents int64) string {
	if cents < 0 {
		return fmt.Sprintf("-$%s.%02d", groupedInt(-(cents / 100)), -(cents % 100))
	}
	return fmt.Sprintf("$%s.%02d", groupedInt(cents/100), cents%100)
}

// unitPrice displays grouped USD millionths without losing precision or padding prices past cents.
func unitPrice(millionths int64) string {
	const perCent = 10000
	const perDollar = 100 * perCent
	if millionths%perCent == 0 {
		return money(millionths / perCent)
	}
	if millionths < 0 {
		return strings.TrimRight(fmt.Sprintf("-$%s.%06d", groupedInt(-(millionths/perDollar)), -(millionths%perDollar)), "0")
	}
	return strings.TrimRight(fmt.Sprintf("$%s.%06d", groupedInt(millionths/perDollar), millionths%perDollar), "0")
}

// quantity formats signed thousandths without trailing zeros.
func quantity(thousandths int64) string {
	sign := ""
	whole, fraction := thousandths/1000, thousandths%1000
	if thousandths < 0 {
		sign, whole, fraction = "-", -whole, -fraction
	}
	if fraction == 0 {
		return fmt.Sprintf("%s%d", sign, whole)
	}
	return strings.TrimRight(fmt.Sprintf("%s%d.%03d", sign, whole, fraction), "0")
}
