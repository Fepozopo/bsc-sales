package web

import (
	"database/sql"
	"errors"
	"net/http"
	"net/url"

	"github.com/Fepozopo/bsc-sales/internal/salesdb"
)

// itemPage holds visible item details and a link back to SKU-filtered invoices.
type itemPage struct {
	Header      headerData
	SKU         string
	Description string
	Inventory   *salesdb.GetItemInventoryRow
	InvoicesURL string
}

// item shows the published inventory for a permitted product line, or identifies
// the item using invoice lines visible under the account's selected sales sources.
func (s site) item(w http.ResponseWriter, r *http.Request) {
	values := r.URL.Query()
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
	page.Header = pageHeader(r, "Item "+page.SKU, "invoices", selected)
	page.InvoicesURL = "/invoices?" + url.Values{"sku": {page.SKU}, "source": selected}.Encode()
	render(w, "item.html", page)
}
