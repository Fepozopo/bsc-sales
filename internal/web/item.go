package web

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/Fepozopo/bsc-sales/internal/salesdb"
)

// itemListPage holds the search text, visible inventory results, and page navigation.
type itemListPage struct {
	Header headerData
	Search string
	Items  []salesdb.SearchInventoryItemsRow
	Pager  reportPage
}

// listItems renders one page of published inventory in the account's product lines.
// The source selection is carried to invoice links and does not grant inventory access.
func (s site) listItems(w http.ResponseWriter, r *http.Request, values url.Values) {
	offset, ok := reportNavigation.offset(w, r)
	if !ok {
		return
	}
	page := itemListPage{
		Header: pageHeader(r, "Items", "items", values["source"]),
		Search: strings.TrimSpace(values.Get("q")),
	}
	scope := reportAccount(r).Scope
	lines := make([]string, 0, len(hotSheetSources))
	for line := range hotSheetSources {
		if canViewInventory(scope, line) {
			lines = append(lines, line)
		}
	}
	encoded, _ := json.Marshal(lines) // A slice of strings always encodes.
	items, err := s.queries.SearchInventoryItems(r.Context(), salesdb.SearchInventoryItemsParams{
		ProductLines: string(encoded), Search: page.Search, PageSize: reportPageSize, PageOffset: offset,
	})
	if err != nil {
		serverError(w, "search_inventory_items", err)
		return
	}
	if len(items) > 0 {
		page.Pager = reportNavigation.paginate(r, offset, items[0].MatchCount)
	} else if offset > 0 {
		http.Redirect(w, r, reportNavigation.url(r, 1), http.StatusFound)
		return
	}
	page.Items = items
	render(w, "items.html", page)
}

// itemPage holds visible item details, invoice history, and the link to the
// invoice explorer filtered to this SKU.
type itemPage struct {
	Header      headerData
	SKU         string
	Description string
	Inventory   *salesdb.GetItemInventoryRow
	InvoicesURL string
	Results     invoiceResults
}

// item opens the catalog unless a SKU is supplied. A SKU opens its permitted
// inventory details or the item description from visible invoices, followed by
// its invoice history under the active sales-source selection.
func (s site) item(w http.ResponseWriter, r *http.Request) {
	values := r.URL.Query()
	if !values.Has("sku") {
		s.listItems(w, r, values)
		return
	}
	sku := values.Get("sku")
	if sku == "" {
		http.NotFound(w, r)
		return
	}
	selected := sourceSelection(values["source"])
	ctx := r.Context()
	inventory, err := s.queries.GetItemInventory(ctx, sku)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		serverError(w, "get_item_inventory", err)
		return
	}

	var page itemPage
	if err == nil && canViewInventory(reportAccount(r).Scope, inventory.ProductLine) {
		page.SKU, page.Description, page.Inventory = inventory.Sku, inventory.Description, &inventory
	} else {
		line, err := s.queries.GetVisibleInvoiceItem(ctx, salesdb.GetVisibleInvoiceItemParams{
			Sku: sku, SalesSources: salesSourcesParam(r, selected),
		})
		if errors.Is(err, sql.ErrNoRows) {
			http.NotFound(w, r)
			return
		}
		if err != nil {
			serverError(w, "get_visible_invoice_item", err)
			return
		}
		page.SKU, page.Description = line.ItemCode, line.ItemCodeDesc
	}
	results, ok := s.loadInvoiceResults(w, r, invoiceNavigation, selected, salesdb.ListInvoicesParams{Sku: page.SKU})
	if !ok {
		return
	}
	page.Results = results
	page.Header = pageHeader(r, "Item "+page.SKU, "items", selected)
	page.InvoicesURL = "/invoices?" + url.Values{"sku": {page.SKU}, "source": selected}.Encode()
	render(w, "item.html", page)
}
