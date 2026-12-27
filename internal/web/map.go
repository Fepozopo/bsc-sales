package web

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"errors"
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
	mapTotals
	URL      string
	Selected bool
	Shade    int
}

// mapZIPReport contains the totals and navigation links for one plotted ZIP.
type mapZIPReport struct {
	mapZIP
	mapTotals
	Radius, HitRadius float64
	ZIPURL            string
}

// mapTotals holds the full count and signed sales for one geographic selection.
type mapTotals struct {
	InvoiceCount int64
	NetSales     int64
}

// salesMapPage describes the map, controls, and invoice results at the current zoom level.
type salesMapPage struct {
	mapTotals
	Header                    headerData
	ViewBox                   string
	Dates                     dateRange
	Salesperson               string
	Sources                   sourceFilter
	State                     mapState
	ZIP                       mapZIP
	USURL, StateURL, ClearURL string
	States                    []mapStateLink
	StateTotals               []mapStateLink
	ZIPs                      []mapZIPReport
	Invoices                  []salesdb.ListInvoicesRow
	OffMapCount               int64
	Pager                     reportPage
}

var usGeography = loadMapGeography()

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

// salesMap serves state totals nationally, a page of ZIPs within a state, or
// a page of invoice details within a ZIP, keeping totals over all matches.
func (s site) salesMap(w http.ResponseWriter, r *http.Request) {
	values := r.URL.Query()
	dates, err := parseDateRange(values)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	offset, ok := reportNavigation.offset(w, r)
	if !ok {
		return
	}
	rep := strings.TrimSpace(values.Get("salesperson"))
	stateCode, zipCode := values.Get("state"), values.Get("zip")
	sources, ok := s.reportSources(w, r)
	if !ok {
		return
	}
	allowedSources := salesSourcesParam(r, sources.Selected)
	page := salesMapPage{
		Header: pageHeader(r, "Sales map", "sales-map", sources.Selected),
		Dates:  dates, Salesperson: rep, Sources: sources,
		USURL:    mapURL(dates, rep, sources.Selected, "", ""),
		ClearURL: mapURL(dateRange{}, "", nil, stateCode, zipCode),
	}
	if stateCode != "" {
		index := slices.IndexFunc(usGeography.States, func(state mapState) bool { return state.Code == stateCode })
		if index == -1 {
			http.NotFound(w, r)
			return
		}
		page.State = usGeography.States[index]
		page.StateURL = mapURL(dates, rep, sources.Selected, stateCode, "")
	}
	if zipCode != "" {
		location, ok := usGeography.location("US", stateCode, zipCode)
		if !ok || location.ZIP != zipCode {
			http.NotFound(w, r)
			return
		}
		page.ZIP = location
	}

	// Hold one read snapshot so an import cannot change totals between the map
	// rollup and the ZIP's invoice query.
	ctx := r.Context()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		serverError(w, "begin_map_read", err)
		return
	}
	defer func() {
		if err := tx.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
			recordRequestError(w, "rollback_map_read", err)
		}
	}()
	queries := s.queries.WithTx(tx)
	locations, err := queries.ListMapLocations(ctx, salesdb.ListMapLocationsParams{
		DateFrom: dates.DateFrom, DateTo: dates.DateTo, Salesperson: rep,
		SalesSources: allowedSources,
	})
	if err != nil {
		serverError(w, "list_map_locations", err)
		return
	}
	states, addressIDs := page.summarize(locations)
	var rows int64
	if page.ZIP.ZIP != "" {
		rows = page.InvoiceCount
	} else if page.State.Code != "" {
		rows = int64(len(page.ZIPs))
	}
	if offset > 0 && offset >= rows {
		http.Redirect(w, r, reportNavigation.url(r, 1), http.StatusFound)
		return
	}
	page.Pager = reportNavigation.paginate(r, offset, rows)
	if len(addressIDs) > 0 {
		ids, _ := json.Marshal(addressIDs) // A slice of integers always encodes.
		page.Invoices, err = queries.ListInvoices(ctx, salesdb.ListInvoicesParams{
			DateFrom: dates.DateFrom, DateTo: dates.DateTo, Salesperson: rep,
			SalesSources: allowedSources, ShipToIds: string(ids),
			PageSize: reportPageSize, PageOffset: offset,
		})
		if err != nil {
			serverError(w, "list_map_invoices", err)
			return
		}
	}
	if err := tx.Commit(); err != nil {
		serverError(w, "commit_map_read", err)
		return
	}
	if page.ZIP.ZIP == "" {
		page.ZIPs = page.ZIPs[offset:page.Pager.Last]
	}
	page.plot(states)
	render(w, "sales-map.html", page)
}

// summarize rolls filtered location counts into the selected geography, keeping
// the national off-map count and the address IDs for invoice drill-down.
func (page *salesMapPage) summarize(locations []salesdb.ListMapLocationsRow) (map[string]mapTotals, []int64) {
	states := make(map[string]mapTotals)
	zips := make(map[mapZIP]mapTotals)
	var addressIDs []int64
	for _, row := range locations {
		location, mapped := usGeography.location(row.Country, row.State, row.Zip)
		if !mapped {
			page.OffMapCount += row.InvoiceCount
		}
		if page.State.Code == "" {
			page.InvoiceCount += row.InvoiceCount
			page.NetSales += row.NetSales
			if mapped {
				total := states[location.State]
				total.InvoiceCount += row.InvoiceCount
				total.NetSales += row.NetSales
				states[location.State] = total
			}
			continue
		}
		if !mapped || location.State != page.State.Code {
			continue
		}
		if page.ZIP.ZIP != "" {
			if location != page.ZIP {
				continue
			}
			addressIDs = append(addressIDs, row.AddressID)
		}
		page.InvoiceCount += row.InvoiceCount
		page.NetSales += row.NetSales
		total := zips[location]
		total.InvoiceCount += row.InvoiceCount
		total.NetSales += row.NetSales
		zips[location] = total
	}

	for point, total := range zips {
		page.ZIPs = append(page.ZIPs, mapZIPReport{mapZIP: point, mapTotals: total})
	}
	slices.SortFunc(page.ZIPs, func(a, b mapZIPReport) int {
		if rank := cmp.Compare(b.InvoiceCount, a.InvoiceCount); rank != 0 {
			return rank
		}
		return cmp.Compare(a.ZIP, b.ZIP)
	})
	return states, addressIDs
}

// plot sets the viewport, styles state outlines, and sizes only the visible ZIP markers.
func (page *salesMapPage) plot(states map[string]mapTotals) {
	x, y, scale := usGeography.viewport(page.State)
	width, height := usGeography.Width*scale, usGeography.Height*scale
	page.ViewBox = fmt.Sprintf("%.2f %.2f %.2f %.2f", x, y, width, height)
	var busiest int64
	for _, total := range states {
		busiest = max(busiest, total.InvoiceCount)
	}
	for _, state := range usGeography.States {
		bounds := state.Bounds
		if bounds[2] < x || bounds[0] > x+width || bounds[3] < y || bounds[1] > y+height {
			continue
		}
		link := mapStateLink{
			mapState: state, URL: mapURL(page.Dates, page.Salesperson, page.Sources.Selected, state.Code, ""),
			Selected:  state.Code == page.State.Code,
			mapTotals: states[state.Code],
		}
		if link.InvoiceCount > 0 {
			// The four shades distinguish quieter states even with a high-volume outlier.
			link.Shade = 1 + int(3*math.Sqrt(float64(link.InvoiceCount)/float64(busiest)))
			page.StateTotals = append(page.StateTotals, link)
		}
		page.States = append(page.States, link)
	}
	slices.SortFunc(page.StateTotals, func(a, b mapStateLink) int {
		if rank := cmp.Compare(b.InvoiceCount, a.InvoiceCount); rank != 0 {
			return rank
		}
		return cmp.Compare(a.Name, b.Name)
	})
	for i := range page.ZIPs {
		zip := &page.ZIPs[i]
		zip.ZIPURL = mapURL(page.Dates, page.Salesperson, page.Sources.Selected, zip.State, zip.ZIP)
		// Compress and cap the radius so a busy ZIP doesn't obscure its neighbors.
		zip.Radius = min(16, 3+2*math.Log2(float64(zip.InvoiceCount))) * scale
		zip.HitRadius = max(zip.Radius, 8*scale)
	}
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
