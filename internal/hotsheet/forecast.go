// Package hotsheet builds private, product-line-specific Excel inventory reports.
package hotsheet

import (
	"math"
	"strings"
	"time"

	"github.com/Fepozopo/bsc-sales/internal/salesdb"
)

const (
	forecastMonths      = 12
	horizonMonths       = 24
	historyYears        = 3
	minHistoryMonths    = 2
	stockoutDayDecimals = 8 // Keep Excel and Go on the same side of midnight.
)

// InvoiceMonths returns the inclusive 2021 baseline and the exclusive upper
// bound for completed months as of both the inventory date and the assumed
// invoice cutoff. The day after either date can open a new eligible month.
func InvoiceMonths(asOf, invoiceThrough time.Time) (time.Time, time.Time) {
	first := time.Date(2021, time.January, 1, 0, 0, 0, 0, time.UTC)
	last := monthStart(invoiceThrough.AddDate(0, 0, 1))
	if cutoff := monthStart(asOf.AddDate(0, 0, 1)); cutoff.Before(last) {
		last = cutoff
	}
	return first, last
}

// monthStart gives the UTC calendar-month boundary for a date.
func monthStart(date time.Time) time.Time {
	return time.Date(date.Year(), date.Month(), 1, 0, 0, 0, 0, time.UTC)
}

// seasonalProfile estimates units in each calendar month from covered history.
// Observations begin at the first positive month. Gaps after that are covered
// zeros, and a negative shipment correction cannot create negative demand.
func seasonalProfile(item salesdb.SkuInventory, history map[string]int64, first, last time.Time) ([12]float64, int) {
	if item.ProductLine == "2021" && keyAccountSKU(item.Sku) {
		cutoff := time.Date(2026, time.February, 1, 0, 0, 0, 0, time.UTC)
		if first.Before(cutoff) {
			first = cutoff
		}
	}
	var seasonal [12]float64
	var observations [12][]float64
	var count int
	var total float64
	for month := first; month.Before(last); month = month.AddDate(0, 1, 0) {
		shipped := units(history[month.Format("2006-01")])
		if count == 0 && shipped <= 0 {
			continue
		}
		shipped = max(shipped, 0)
		index := month.Month() - 1
		observations[index] = append(observations[index], shipped)
		total += shipped
		count++
	}
	if count < minHistoryMonths {
		return seasonal, count
	}
	for index, values := range observations {
		if len(values) == 0 {
			seasonal[index] = total / float64(count)
			continue
		}
		n := min(len(values), historyYears)
		var weighted, weightSum float64
		for offset := range n {
			weight := float64(n - offset)
			weighted += values[len(values)-1-offset] * weight
			weightSum += weight
		}
		seasonal[index] = weighted / weightSum
	}
	return seasonal, count
}

// keyAccountSKU identifies the legacy 2021 items whose history changed when
// the key account moved to custom SKUs in February 2026.
func keyAccountSKU(sku string) bool {
	switch strings.ToUpper(sku) {
	case "BD1001FJ", "BD1006F", "BD1028", "BD1044", "BD1046F", "BD1048FJ",
		"BP1002", "CS1003", "CS1005", "FC1005", "GR1016FJ", "HY1048FB",
		"HY1071", "HY1071B", "LV1010", "MD1011", "MI1011", "MI1014",
		"PJ1011", "PJ1031", "PJ1032", "RL1003", "SP1001F", "TY1007",
		"TY1019", "TY1019B", "TY1020", "TY1023", "TY1023B", "TY1025", "TY1025B",
		"TY1028F", "VD1029J":
		return true
	}
	return false
}

// forecastSegment allocates the portion of a calendar month's demand between
// the start and end dates. Cumulative units and elapsed months are measured
// before the segment and are shared by the Go baseline and Excel what-if.
type forecastSegment struct {
	start                                       time.Time
	daysInMonth                                 int
	fullMonthUnits, demand, cumulative, elapsed float64
}

// forecastWindow spreads seasonal demand uniformly across each month, prorating
// the first and last months if needed. Only segments with demand need lookup rows.
func forecastWindow(monthly [12]float64, start time.Time, months int) ([]forecastSegment, float64) {
	lastMonth := monthStart(start).AddDate(0, months, 0)
	end := lastMonth.AddDate(0, 0, min(start.Day(), lastMonth.AddDate(0, 1, -1).Day())-1)
	var segments []forecastSegment
	var cumulative, elapsed float64
	for month := monthStart(start); month.Before(end); month = month.AddDate(0, 1, 0) {
		next := month.AddDate(0, 1, 0)
		begin, finish := month, next
		if begin.Before(start) {
			begin = start
		}
		if finish.After(end) {
			finish = end
		}
		days := next.AddDate(0, 0, -1).Day()
		fraction := finish.Sub(begin).Hours() / (24 * float64(days))
		monthlyUnits := monthly[month.Month()-1]
		demand := monthlyUnits * fraction
		if demand > 0 {
			segments = append(segments, forecastSegment{begin, days, monthlyUnits, demand, cumulative, elapsed})
		}
		cumulative += demand
		elapsed += fraction
	}
	return segments, cumulative
}

// depletion reports elapsed months and a daily stockout date. When stock is
// exhausted already, the date is the snapshot date. A zero date with positive
// stock means no depletion within the provided segments.
func depletion(segments []forecastSegment, available float64, asOf time.Time) (float64, time.Time) {
	if available <= 0 {
		return 0, asOf
	}
	precision := math.Pow10(stockoutDayDecimals)
	for _, segment := range segments {
		if available <= segment.cumulative+segment.demand {
			fraction := (available - segment.cumulative) / segment.fullMonthUnits
			days := math.Round(fraction*float64(segment.daysInMonth)*precision) / precision
			return segment.elapsed + fraction, segment.start.AddDate(0, 0, int(math.Floor(days)))
		}
	}
	return 0, time.Time{}
}
