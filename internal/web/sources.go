package web

import (
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
)

// sourceSelection holds the explicitly selected source codes. No selection
// means all reportable sources; a selected empty string means (Blank).
type sourceSelection []string

// sqlValue encodes the selection for SQLite's json_each; an empty parameter
// lets a query include every reportable source.
func (selection sourceSelection) sqlValue() string {
	if len(selection) == 0 {
		return ""
	}
	codes, _ := json.Marshal([]string(selection)) // A slice of strings always encodes.
	return string(codes)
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

// sourceFilter holds the report's available source choices and active selection.
type sourceFilter struct {
	Options  []string
	Selected sourceSelection
}

// reportSources loads the source choices and selection for a report form,
// returning false after writing an error response if the query fails.
func (s site) reportSources(w http.ResponseWriter, r *http.Request) (sourceFilter, bool) {
	options, err := s.queries.ListSalesSources(r.Context())
	if err != nil {
		serverError(w, err)
		return sourceFilter{}, false
	}
	return sourceFilter{Options: options, Selected: r.URL.Query()["source"]}, true
}
