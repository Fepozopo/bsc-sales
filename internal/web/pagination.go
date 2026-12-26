package web

import (
	"net/http"
	"net/url"
	"strconv"
)

const reportPageSize = 50

// pageNavigation identifies a pager's query parameter, destination, and accessible name.
type pageNavigation struct {
	param, fragment, label string
}

var (
	reportNavigation  = pageNavigation{param: "page", label: "Pagination"}
	invoiceNavigation = pageNavigation{param: "invoice_page", fragment: "invoice-history", label: "Invoice history pagination"}
	itemNavigation    = pageNavigation{param: "item_page", fragment: "item-history", label: "Item history pagination"}
)

// reportPage holds the displayed range, full match count, and page navigation.
type reportPage struct {
	First, Last, Total   int64
	PreviousURL, NextURL string
	Current, LastPage    int64
	Links                []pageLink
	JumpPath             string
	JumpFilters          url.Values
	Param, Label         string
}

// pageLink describes a numbered page or, when Number is zero, a gap between links.
type pageLink struct {
	Number int64
	URL    string
}

// offset reads this pager's one-based page parameter and returns its row offset.
// It writes a bad request response for an invalid page number.
func (nav pageNavigation) offset(w http.ResponseWriter, r *http.Request) (int64, bool) {
	value := r.URL.Query().Get(nav.param)
	if value == "" {
		return 0, true
	}
	page, err := strconv.ParseInt(value, 10, 32)
	if err != nil || page < 1 {
		http.Error(w, "Enter a positive page number.", http.StatusBadRequest)
		return 0, false
	}
	return (page - 1) * reportPageSize, true
}

// paginate builds the numbered links and jump form, preserving the filters and other pagers.
func (nav pageNavigation) paginate(r *http.Request, offset, total int64) reportPage {
	page := reportPage{Total: total, Param: nav.param, Label: nav.label}
	if total == 0 {
		return page
	}
	page.First = offset + 1
	page.Last = min(offset+reportPageSize, total)
	page.Current = offset/reportPageSize + 1
	page.LastPage = (total-1)/reportPageSize + 1
	if page.Current > 1 {
		page.PreviousURL = nav.url(r, page.Current-1)
	}
	if page.Current < page.LastPage {
		page.NextURL = nav.url(r, page.Current+1)
	}

	// Keep five nearby page numbers, shifting the group toward the available
	// pages at either end so the control stays useful on the first and last pages.
	const visiblePages = 5
	first := max(1, min(page.Current-visiblePages/2, page.LastPage-visiblePages+1))
	last := min(first+visiblePages-1, page.LastPage)
	if first > 1 {
		page.Links = append(page.Links, pageLink{Number: 1, URL: nav.url(r, 1)})
		if first > 2 {
			page.Links = append(page.Links, pageLink{})
		}
	}
	for number := first; number <= last; number++ {
		page.Links = append(page.Links, pageLink{Number: number, URL: nav.url(r, number)})
	}
	if last < page.LastPage {
		if last+1 < page.LastPage {
			page.Links = append(page.Links, pageLink{})
		}
		page.Links = append(page.Links, pageLink{Number: page.LastPage, URL: nav.url(r, page.LastPage)})
	}
	if page.LastPage > visiblePages {
		page.JumpPath = (&url.URL{Path: r.URL.Path, RawPath: r.URL.RawPath, Fragment: nav.fragment}).String()
		page.JumpFilters = r.URL.Query()
		page.JumpFilters.Del(nav.param)
	}
	return page
}

// url returns the report's local URL with this pager set to the requested page.
func (nav pageNavigation) url(r *http.Request, page int64) string {
	values := r.URL.Query()
	if page == 1 {
		values.Del(nav.param)
	} else {
		values.Set(nav.param, strconv.FormatInt(page, 10))
	}
	return (&url.URL{Path: r.URL.Path, RawPath: r.URL.RawPath, RawQuery: values.Encode(), Fragment: nav.fragment}).String()
}
