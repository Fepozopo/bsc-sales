// Package web serves the sales explorer from the supplied reporting queries.
package web

import (
	"bytes"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Fepozopo/bsc-sales/internal/salesdb"
)

//go:embed templates/*.html style.css mapdata/us.json
var assets embed.FS

var templates = template.Must(template.New("").Funcs(template.FuncMap{
	"money":      money,
	"groupedInt": groupedInt,
	"pageHeader": pageHeader,
	"unitPrice":  unitPrice,
	"pathEscape": url.PathEscape,
	"quantity":   quantity,
}).ParseFS(assets, "templates/*.html"))

// site serves the home screen and reports, using generated SQLite queries for report data.
type site struct {
	db      *sql.DB
	queries *salesdb.Queries
}

// headerData holds the document title, reporting selection, and active navigation section.
type headerData struct {
	Title   string
	Sources sourceSelection
	Section string
}

// pageHeader supplies the shared header with the section chosen by each page template.
func pageHeader(title string, sources sourceSelection, section string) headerData {
	return headerData{Title: title, Sources: sources, Section: section}
}

// homePage supplies the title and empty report filters for the shared header.
type homePage struct {
	Title   string
	Sources sourceFilter
}

// invoiceListPage holds invoice results for the explorer or a single salesperson.
type invoiceListPage struct {
	Title       string
	Filters     salesdb.ListInvoicesParams
	Sources     sourceFilter
	Salesperson salesdb.Salesperson
	Invoices    []salesdb.ListInvoicesRow
	SalesTotal  int64
	Pager       reportPage
}

// invoicePage holds the complete invoice and the source selection for its links.
type invoicePage struct {
	Title   string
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
	Title           string
	Customer        salesdb.GetCustomerRow
	AddressSearch   string
	AddressMatches  []customerAddressMatch
	MoreAddresses   bool
	ActiveAddress   salesdb.FindCustomerAddressesRow
	AllAddressesURL string
	Dates           dateRange
	Sources         sourceFilter
	ClearDatesURL   string
	Invoices        []salesdb.ListCustomerInvoicesRow
	Items           []salesdb.ListCustomerItemsRow
	Summary         salesdb.GetCustomerHistorySummaryRow
	InvoicePager    reportPage
	ItemPager       reportPage
}

// customerAddressMatch pairs a historical ship-to address with its filter link.
type customerAddressMatch struct {
	salesdb.FindCustomerAddressesRow
	URL string
}

const customerAddressResultLimit = 20

// inactiveCustomersPage holds the cutoff, active source filter, and one page of matching customers.
type inactiveCustomersPage struct {
	Title     string
	Cutoff    string
	Sources   sourceFilter
	Customers []salesdb.ListInactiveCustomersRow
	Pager     reportPage
}

// NewHandler returns the home and reporting routes, using db for report queries.
func NewHandler(db *sql.DB) http.Handler {
	s := site{db: db, queries: salesdb.New(db)}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", home)
	mux.HandleFunc("GET /invoices", s.listInvoices)
	mux.HandleFunc("GET /invoices/{invoice}", s.invoice)
	mux.HandleFunc("GET /invoices/{invoice}/{type}", s.invoice)
	mux.HandleFunc("GET /salespeople/{salesperson}", s.salesperson)
	mux.HandleFunc("GET /customers/{customer}", s.customer)
	mux.HandleFunc("GET /inactive-customers", s.inactiveCustomers)
	mux.HandleFunc("GET /sales-map", s.salesMap)
	mux.HandleFunc("GET /style.css", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFileFS(w, r, assets, "style.css")
	})
	return mux
}

// home renders the landing page and redirects bookmarked invoice queries to the explorer.
func home(w http.ResponseWriter, r *http.Request) {
	if r.URL.RawQuery != "" {
		http.Redirect(w, r, "/invoices?"+r.URL.RawQuery, http.StatusFound)
		return
	}
	render(w, "home.html", homePage{Title: "Home"})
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
	s.showInvoices(w, r, invoiceListPage{Title: "Invoices", Filters: filters})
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
// and sales-source filters.
func (s site) salesperson(w http.ResponseWriter, r *http.Request) {
	rep, err := s.queries.GetSalesperson(r.Context(), r.PathValue("salesperson"))
	if errors.Is(err, sql.ErrNoRows) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		serverError(w, err)
		return
	}
	dates, err := parseDateRange(r.URL.Query())
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	s.showInvoices(w, r, invoiceListPage{
		Title: rep.Name, Salesperson: rep,
		Filters: salesdb.ListInvoicesParams{
			SalespersonNo: rep.SalespersonNo, DateFrom: dates.DateFrom, DateTo: dates.DateTo,
		},
	})
}

// showInvoices fetches one page of matching invoices with the totals for all
// matches under the active filters.
func (s site) showInvoices(w http.ResponseWriter, r *http.Request, page invoiceListPage) {
	offset, ok := reportNavigation.offset(w, r)
	if !ok {
		return
	}
	sources, ok := s.reportSources(w, r)
	if !ok {
		return
	}
	page.Sources = sources
	page.Filters.SalesSources = sources.Selected.sqlValue()
	page.Filters.PageSize = reportPageSize
	page.Filters.PageOffset = offset
	invoices, err := s.queries.ListInvoices(r.Context(), page.Filters)
	if err != nil {
		serverError(w, err)
		return
	}
	page.Invoices = invoices
	if len(invoices) > 0 {
		page.Pager = reportNavigation.paginate(r, offset, invoices[0].MatchCount)
		page.SalesTotal = invoices[0].MatchSales
	} else if offset > 0 {
		http.Redirect(w, r, reportNavigation.url(r, 1), http.StatusFound)
		return
	}
	render(w, "invoices.html", page)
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
		Cutoff: cutoff, SalesSources: sources.Selected.sqlValue(),
		PageSize: reportPageSize, PageOffset: offset,
	})
	if err != nil {
		serverError(w, err)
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
		Title: "Inactive customers", Cutoff: cutoff, Sources: sources, Customers: customers, Pager: pager,
	})
}

// invoice loads the requested document and all of its lines within the selected
// sources. If an old number-only URL matches multiple types, it opens the search
// results so the user can choose the intended document.
func (s site) invoice(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	selected := sourceSelection(r.URL.Query()["source"])
	number := r.PathValue("invoice")
	documents, err := s.queries.FindInvoiceDocuments(ctx, salesdb.FindInvoiceDocumentsParams{
		InvoiceNo: number, ErpInvoiceType: r.PathValue("type"), SalesSources: selected.sqlValue(),
	})
	if err != nil {
		serverError(w, err)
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
	lines, err := s.queries.ListInvoiceLines(ctx, invoice.OrderID)
	if err != nil {
		serverError(w, err)
		return
	}
	render(w, "invoice.html", invoicePage{
		Title: "Invoice " + invoice.InvoiceNo, Invoice: invoice, Lines: lines,
		Sources: sourceFilter{Selected: selected},
	})
}

// customer renders independently paged invoice and item histories and their
// full summary under the selected sales sources, address, and dates.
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
	customer, err := s.queries.GetCustomer(ctx, customerNo)
	if errors.Is(err, sql.ErrNoRows) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		serverError(w, err)
		return
	}
	values := r.URL.Query()
	dates, err := parseDateRange(values)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var addressID int64
	if selection := values.Get("address"); selection != "" {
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
	selected := sources.Selected.sqlValue()

	// Read address choices and histories from the same snapshot during an import.
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		serverError(w, err)
		return
	}
	defer func() {
		if err := tx.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
			log.Printf("close customer history read transaction: %v", err)
		}
	}()
	queries := s.queries.WithTx(tx)
	var active salesdb.FindCustomerAddressesRow
	if addressID != 0 {
		matches, err := queries.FindCustomerAddresses(ctx, salesdb.FindCustomerAddressesParams{
			CustomerNo: customerNo, AddressID: addressID, ResultLimit: 1,
		})
		if err != nil {
			serverError(w, err)
			return
		}
		if len(matches) == 0 {
			http.NotFound(w, r)
			return
		}
		active = matches[0]
	}

	addressSearch := strings.TrimSpace(values.Get("address_q"))
	var addresses []salesdb.FindCustomerAddressesRow
	if addressSearch != "" {
		addresses, err = queries.FindCustomerAddresses(ctx, salesdb.FindCustomerAddressesParams{
			CustomerNo: customerNo, AddressSearch: addressSearch, ResultLimit: customerAddressResultLimit + 1,
		})
		if err != nil {
			serverError(w, err)
			return
		}
	}

	summary, err := queries.GetCustomerHistorySummary(ctx, salesdb.GetCustomerHistorySummaryParams{
		CustomerNo: customerNo, AddressID: addressID, DateFrom: dates.DateFrom, DateTo: dates.DateTo,
		SalesSources: selected,
	})
	if err != nil {
		serverError(w, err)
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
		CustomerNo: customerNo, AddressID: addressID, DateFrom: dates.DateFrom, DateTo: dates.DateTo,
		SalesSources: selected, PageSize: reportPageSize, PageOffset: invoiceOffset,
	})
	if err != nil {
		serverError(w, err)
		return
	}
	items, err := queries.ListCustomerItems(ctx, salesdb.ListCustomerItemsParams{
		CustomerNo: customerNo, AddressID: addressID, DateFrom: dates.DateFrom, DateTo: dates.DateTo,
		SalesSources: selected, PageSize: reportPageSize, PageOffset: itemOffset,
	})
	if err != nil {
		serverError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		serverError(w, err)
		return
	}
	filterValues := url.Values{"source": sources.Selected}
	if addressID != 0 {
		filterValues.Set("address", strconv.FormatInt(addressID, 10))
	}
	customerURL := url.URL{Path: r.URL.Path, RawPath: r.URL.RawPath, RawQuery: filterValues.Encode()}
	clearDatesURL := customerURL.String()
	filterValues.Del("address")
	if dates.DateFrom != "" {
		filterValues.Set("from", dates.DateFrom)
	}
	if dates.DateTo != "" {
		filterValues.Set("to", dates.DateTo)
	}
	customerURL.RawQuery = filterValues.Encode()
	allAddressesURL := customerURL.String()
	matchCount := min(len(addresses), customerAddressResultLimit)
	addressMatches := make([]customerAddressMatch, 0, matchCount)
	for _, address := range addresses[:matchCount] {
		filterValues.Set("address", strconv.FormatInt(address.AddressID, 10))
		customerURL.RawQuery = filterValues.Encode()
		addressMatches = append(addressMatches, customerAddressMatch{FindCustomerAddressesRow: address, URL: customerURL.String()})
	}

	render(w, "customer.html", customerPage{
		Title: customer.BillToName, Customer: customer, ActiveAddress: active,
		AddressSearch: addressSearch, AddressMatches: addressMatches, MoreAddresses: len(addresses) > matchCount,
		AllAddressesURL: allAddressesURL,
		Dates:           dates, Sources: sources, ClearDatesURL: clearDatesURL,
		Invoices: invoices, Items: items, Summary: summary,
		InvoicePager: invoiceNavigation.paginate(r, invoiceOffset, summary.InvoiceCount),
		ItemPager:    itemNavigation.paginate(r, itemOffset, summary.ItemCount),
	})
}

// render buffers the named template with its data so template errors can return
// a clean HTTP 500. It logs write errors after handing the response to HTTP.
func render(w http.ResponseWriter, name string, data any) {
	var body bytes.Buffer
	if err := templates.ExecuteTemplate(&body, name, data); err != nil {
		serverError(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if _, err := body.WriteTo(w); err != nil {
		// The client may already have received part of the page.
		log.Printf("write report template %s: %v", name, err)
	}
}

// serverError logs internal errors and serves a short, generic response.
func serverError(w http.ResponseWriter, err error) {
	log.Printf("serve report: %v", err)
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
