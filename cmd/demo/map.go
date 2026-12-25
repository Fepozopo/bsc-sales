package main

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/Fepozopo/bsc-sales/internal/salesdb"
)

// mapGeography contains the state outlines and Census ZCTA points in the same
// projected coordinate space. ZIPs are indexed by five-digit code.
type mapGeography struct {
	Width, Height float64
	States        []mapState
	ZIPs          map[string]mapZIP
}

// mapState holds a postal code, state name, and projected SVG outline and bounds.
type mapState struct {
	Code, Name, Path string
	Bounds           [4]float64 // min X, min Y, max X, max Y.
}

// mapZIP identifies a supported state and ZIP pair and its display position.
// The ZIP is supplied by the lookup key rather than repeated in the asset.
type mapZIP struct {
	State, ZIP string
	X, Y       float64
}

// mapStateLink is a state outline with its filtered report link.
type mapStateLink struct {
	mapState
	URL      string
	Selected bool
}

// mapZIPReport contains the totals and navigation links for one plotted ZIP.
type mapZIPReport struct {
	mapZIP
	InvoiceCount      int
	NetSales          int64
	Radius, HitRadius float64
	StateURL, ZIPURL  string
	Selected          bool
}

// mapInvoice records whether a filtered invoice has a supported map location.
type mapInvoice struct {
	salesdb.ListInvoicesRow
	Mapped bool
}

// salesMapPage describes the map, controls, and invoice results at the current zoom level.
type salesMapPage struct {
	Title, ViewBox            string
	Dates                     dateRange
	Salesperson               string
	Sources                   sourceFilter
	State                     mapState
	ZIP                       mapZIP
	USURL, StateURL, ClearURL string
	States                    []mapStateLink
	ZIPs                      []mapZIPReport
	Invoices                  []mapInvoice
	NetSales                  int64
	OffMapCount               int
}

var demoGeography = loadMapGeography()

// loadMapGeography decodes checked-in geometry once at startup.
func loadMapGeography() mapGeography {
	var geography mapGeography
	data, err := assets.ReadFile("mapdata/us.json")
	if err != nil {
		panic(err)
	}
	if err := json.Unmarshal(data, &geography); err != nil {
		panic(err)
	}
	return geography
}

// salesMap serves a national, state, or ZIP report using the explorer's invoice filters.
func (s site) salesMap(w http.ResponseWriter, r *http.Request) {
	values := r.URL.Query()
	dates, err := parseDateRange(values)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	rep := strings.TrimSpace(values.Get("salesperson"))
	stateCode, zipCode := values.Get("state"), values.Get("zip")
	sources, ok := s.reportSources(w, r)
	if !ok {
		return
	}
	page := salesMapPage{
		Title: "Sales map", Dates: dates, Salesperson: rep, Sources: sources,
		USURL:    mapURL(dates, rep, sources.Selected, "", ""),
		ClearURL: mapURL(dateRange{}, "", nil, stateCode, zipCode),
	}
	if stateCode != "" {
		index := slices.IndexFunc(demoGeography.States, func(state mapState) bool { return state.Code == stateCode })
		if index == -1 {
			http.NotFound(w, r)
			return
		}
		page.State = demoGeography.States[index]
		page.StateURL = mapURL(dates, rep, sources.Selected, stateCode, "")
	}
	if zipCode != "" {
		location, ok := demoGeography.location("US", stateCode, zipCode)
		if !ok || location.ZIP != zipCode {
			http.NotFound(w, r)
			return
		}
		page.ZIP = location
	}

	invoices, err := s.queries.ListInvoices(r.Context(), salesdb.ListInvoicesParams{
		DateFrom: dates.DateFrom, DateTo: dates.DateTo, Salesperson: rep,
		SalesSources: sources.Selected.sqlValue(),
	})
	if err != nil {
		serverError(w, err)
		return
	}
	page.populate(invoices)
	render(w, "sales-map.html", page)
}

// populate builds the plotted aggregates and panel from the same filtered
// invoices, keeping the national off-map count available at every zoom level.
func (page *salesMapPage) populate(invoices []salesdb.ListInvoicesRow) {
	totals := make(map[mapZIP]mapZIPReport)
	for _, invoice := range invoices {
		location, mapped := demoGeography.location(invoice.Country, invoice.State, invoice.Zip)
		if !mapped {
			page.OffMapCount++
		}
		if page.State.Code != "" && location.State != page.State.Code {
			continue
		}
		if mapped {
			total := totals[location]
			total.InvoiceCount++
			total.NetSales += invoice.SalesAmount
			totals[location] = total
		}
		if page.ZIP.ZIP != "" && location != page.ZIP {
			continue
		}
		page.Invoices = append(page.Invoices, mapInvoice{ListInvoicesRow: invoice, Mapped: mapped})
		page.NetSales += invoice.SalesAmount
	}

	x, y, scale := demoGeography.viewport(page.State)
	width, height := demoGeography.Width*scale, demoGeography.Height*scale
	page.ViewBox = fmt.Sprintf("%.2f %.2f %.2f %.2f", x, y, width, height)
	for _, state := range demoGeography.States {
		bounds := state.Bounds
		if bounds[2] < x || bounds[0] > x+width || bounds[3] < y || bounds[1] > y+height {
			continue
		}
		page.States = append(page.States, mapStateLink{
			mapState: state, URL: mapURL(page.Dates, page.Salesperson, page.Sources.Selected, state.Code, ""),
			Selected: state.Code == page.State.Code,
		})
	}

	for location, total := range totals {
		total.mapZIP = location
		total.StateURL = mapURL(page.Dates, page.Salesperson, page.Sources.Selected, location.State, "")
		total.ZIPURL = mapURL(page.Dates, page.Salesperson, page.Sources.Selected, location.State, location.ZIP)
		total.Selected = location == page.ZIP
		// An area proportional to invoice count needs a square-root radius.
		// Scale both the dot and its click target to offset the state zoom.
		total.Radius = 6 * math.Sqrt(float64(total.InvoiceCount)) * scale
		total.HitRadius = max(total.Radius, 13*scale)
		page.ZIPs = append(page.ZIPs, total)
	}
	slices.SortFunc(page.ZIPs, func(a, b mapZIPReport) int { return strings.Compare(a.ZIP, b.ZIP) })
}

// location returns the projected ZCTA point only when the explicit U.S. ship-to
// country and historical state match. It accepts both forms of ZIP+4.
func (geography mapGeography) location(country, state, postal string) (mapZIP, bool) {
	if !strings.EqualFold(strings.TrimSpace(country), "US") {
		return mapZIP{}, false
	}
	postal = strings.TrimSpace(postal)
	zip, suffix, extended := strings.Cut(postal, "-")
	if !extended && len(postal) == 9 {
		zip, suffix, extended = postal[:5], postal[5:], true
	}
	if len(zip) != 5 || (extended && len(suffix) != 4) ||
		strings.IndexFunc(zip+suffix, func(c rune) bool { return c < '0' || c > '9' }) >= 0 {
		return mapZIP{}, false
	}
	state = strings.ToUpper(strings.TrimSpace(state))
	location, ok := geography.ZIPs[zip]
	if !ok || location.State != state {
		return mapZIP{}, false
	}
	location.ZIP = zip
	return location, true
}

// viewport returns a padded viewBox origin and scale for the selected state
// while preserving the aspect ratio of the full national map.
func (geography mapGeography) viewport(state mapState) (x, y, scale float64) {
	if state.Code == "" {
		return 0, 0, 1
	}
	left, top, right, bottom := state.Bounds[0], state.Bounds[1], state.Bounds[2], state.Bounds[3]
	const padding = 1.25
	scale = max((right-left)/geography.Width, (bottom-top)/geography.Height) * padding
	return (left + right - geography.Width*scale) / 2,
		(top + bottom - geography.Height*scale) / 2, scale
}

// mapURL links to a geographic selection without losing the active report filters.
func mapURL(dates dateRange, salesperson string, sources sourceSelection, state, zip string) string {
	values := url.Values{"source": sources}
	for name, value := range map[string]string{
		"from": dates.DateFrom, "to": dates.DateTo, "salesperson": salesperson, "state": state, "zip": zip,
	} {
		if value != "" {
			values.Set(name, value)
		}
	}
	return (&url.URL{Path: "/sales-map", RawQuery: values.Encode()}).String()
}
