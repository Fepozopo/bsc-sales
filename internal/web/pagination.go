package web

import (
	"net/http"
	"net/url"
	"strconv"
)

const reportPageSize = 50

// reportPage holds the displayed range, full match count, and page navigation.
type reportPage struct {
	First, Last, Total   int64
	PreviousURL, NextURL string
	Current, LastPage    int64
	Links                []pageLink
	JumpPath             string
	JumpFilters          url.Values
}

// pageLink describes a numbered page or, when Number is zero, a gap between links.
type pageLink struct {
	Number int64
	URL    string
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

// paginate builds the numbered links and jump form, preserving the report's filters.
func paginate(r *http.Request, offset, total int64) reportPage {
	page := reportPage{Total: total}
	if total == 0 {
		return page
	}
	page.First = offset + 1
	page.Last = min(offset+reportPageSize, total)
	page.Current = offset/reportPageSize + 1
	page.LastPage = (total-1)/reportPageSize + 1
	if page.Current > 1 {
		page.PreviousURL = pageURL(r, page.Current-1)
	}
	if page.Current < page.LastPage {
		page.NextURL = pageURL(r, page.Current+1)
	}

	// Keep five nearby page numbers, shifting the group toward the available
	// pages at either end so the control stays useful on the first and last pages.
	const visiblePages = 5
	first := max(1, min(page.Current-visiblePages/2, page.LastPage-visiblePages+1))
	last := min(first+visiblePages-1, page.LastPage)
	if first > 1 {
		page.Links = append(page.Links, pageLink{Number: 1, URL: pageURL(r, 1)})
		if first > 2 {
			page.Links = append(page.Links, pageLink{})
		}
	}
	for number := first; number <= last; number++ {
		page.Links = append(page.Links, pageLink{Number: number, URL: pageURL(r, number)})
	}
	if last < page.LastPage {
		if last+1 < page.LastPage {
			page.Links = append(page.Links, pageLink{})
		}
		page.Links = append(page.Links, pageLink{Number: page.LastPage, URL: pageURL(r, page.LastPage)})
	}
	if page.LastPage > visiblePages {
		page.JumpPath = r.URL.EscapedPath()
		page.JumpFilters = r.URL.Query()
		page.JumpFilters.Del("page")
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
