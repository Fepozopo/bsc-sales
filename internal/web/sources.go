package web

import (
	"encoding/json"
	"net/http"
	"net/url"
	"slices"

	"github.com/Fepozopo/bsc-sales/internal/access"
)

// reportAccountKey is the context key for the account resolved by sign-in.
type reportAccountKey struct{}

// reportAccount returns the account attached by trusted middleware. Without one,
// the zero value grants no sources.
func reportAccount(r *http.Request) access.Account {
	account, _ := r.Context().Value(reportAccountKey{}).(access.Account)
	return account
}

// sourceSelection holds the explicitly selected source codes. No selection
// means all sources granted to the account; a selected empty string means (Blank).
type sourceSelection []string

// salesSourcesParam encodes the intersection of the account grant and the report
// filter for SQLite. Each document must match a single source in the intersection,
// including documents shared by two sources.
func salesSourcesParam(r *http.Request, selected sourceSelection) string {
	scope := reportAccount(r).Scope
	codes := selected
	switch {
	case scope.All && len(selected) == 0:
		return "null" // The SQL queries reserve JSON null for an explicit all-sources grant.
	case !scope.All && len(selected) == 0:
		codes = scope.Sources
	case !scope.All:
		codes = slices.DeleteFunc(slices.Clone(scope.Sources), func(code string) bool {
			return !selected.Contains(code)
		})
	}
	if len(codes) == 0 {
		return "[]"
	}
	encoded, _ := json.Marshal(codes) // A slice of strings always encodes.
	return string(encoded)
}

// Contains reports whether the checkbox for code is explicitly selected.
func (selection sourceSelection) Contains(code string) bool {
	return slices.Contains(selection, code)
}

// URL adds the selection to a report path without changing its escaped segments.
func (selection sourceSelection) URL(path string) string {
	if len(selection) == 0 {
		return path
	}
	return path + "?" + url.Values{"source": selection}.Encode()
}

// InvoiceURL builds a document link that preserves the source selection and
// includes the ERP type when available to distinguish reused invoice numbers.
func (selection sourceSelection) InvoiceURL(number, erpType string) string {
	path := "/invoices/" + url.PathEscape(number)
	if erpType != "" {
		path += "/" + url.PathEscape(erpType)
	}
	return selection.URL(path)
}

// ItemURL links to a SKU's inventory and carries the sales source selection for
// its invoice information. A query value accommodates codes with path separators.
func (selection sourceSelection) ItemURL(sku string) string {
	return "/items?" + url.Values{"sku": {sku}, "source": selection}.Encode()
}

// sourceFilter holds the report's available source choices and active selection.
type sourceFilter struct {
	Options  []string
	Selected sourceSelection
}

// reportSources loads the account's available source choices and the report selection,
// returning false after writing an error response if the query fails.
func (s site) reportSources(w http.ResponseWriter, r *http.Request) (sourceFilter, bool) {
	options, err := s.queries.ListSalesSources(r.Context(), salesSourcesParam(r, nil))
	if err != nil {
		serverError(w, "list_sales_sources", err)
		return sourceFilter{}, false
	}
	return sourceFilter{Options: options, Selected: r.URL.Query()["source"]}, true
}
