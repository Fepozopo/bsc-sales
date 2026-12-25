package web

import (
	"net/http"
	"net/url"
	"strconv"
)

const reportPageSize = 50

// reportPage holds the displayed range, full match count, and navigation links.
type reportPage struct {
	First, Last, Total   int64
	PreviousURL, NextURL string
}

// pageOffset reads the one-based page parameter and returns its row offset.
// It writes a bad request response for an invalid page number.
func pageOffset(w http.ResponseWriter, r *http.Request) (int64, bool) {
	value := r.URL.Query().Get("page")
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

// paginate builds links that preserve all the report's current filters.
func paginate(r *http.Request, offset, total int64) reportPage {
	page := reportPage{Total: total}
	if total == 0 {
		return page
	}
	page.First = offset + 1
	page.Last = min(offset+reportPageSize, total)
	number := offset/reportPageSize + 1
	if number > 1 {
		page.PreviousURL = pageURL(r, number-1)
	}
	if page.Last < total {
		page.NextURL = pageURL(r, number+1)
	}
	return page
}

// pageURL returns the current report's local URL for the requested page.
func pageURL(r *http.Request, page int64) string {
	values := r.URL.Query()
	if page == 1 {
		values.Del("page")
	} else {
		values.Set("page", strconv.FormatInt(page, 10))
	}
	return (&url.URL{Path: r.URL.Path, RawPath: r.URL.RawPath, RawQuery: values.Encode()}).String()
}
