package web

import (
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/Fepozopo/bsc-sales/internal/salesdb"
)

// The comparison is shown first and serves as the baseline for changes.
const (
	trendComparison = iota
	trendSales
)

// trendsPage holds the filters and the calendar comparison rendered by Sales Trends.
type trendsPage struct {
	Header        headerData
	Sources       sourceFilter
	Years         []int64
	Year, Compare int64
	Message       string
	YearToDate    bool
	Periods       [2]trendPeriod
	Months        []trendMonth
	Change        int64
	Percent       string
	Low, High     int64
	ZeroY         float64
}

// trendPeriod holds the inclusive cutoff and signed total for one calendar year.
type trendPeriod struct {
	Through time.Time
	Total   int64
}

// trendMonth holds the same calendar month in both series and its dollar and percentage changes.
type trendMonth struct {
	Name, ShortName string
	Values          [2]trendValue
	Change          int64
	Percent         string
	LabelX          int
}

// trendValue holds a monthly amount and its bar geometry; months outside the
// period have Included false and are left blank instead of reported as zero.
type trendValue struct {
	Included, Partial bool
	Sales             int64
	X                 int
	Y, Height         float64
}

// salesTrends renders signed monthly sales for two visible years, using today in
// the reporting timezone to determine the year-to-date cutoff.
func (s site) salesTrends(w http.ResponseWriter, r *http.Request, today time.Time) {
	sources, ok := s.reportSources(w, r)
	if !ok {
		return
	}
	years, err := s.queries.ListSalesYears(r.Context(), salesSourcesParam(r, nil))
	if err != nil {
		serverError(w, "list_sales_years", err)
		return
	}
	page := trendsPage{
		Header:  pageHeader(r, "Sales Trends", "sales-trends", sources.Selected),
		Sources: sources, Years: years,
	}
	if len(years) < 2 {
		page.Message = "There isn’t enough sales history to compare. At least two visible years are needed."
		render(w, "sales-trends.html", page)
		return
	}
	values := r.URL.Query()
	page.Year, page.Compare, err = selectTrendYears(years, values, today)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if page.Compare == 0 {
		page.Message = "There aren’t two completed years to compare by default. Choose any two available years."
		render(w, "sales-trends.html", page)
		return
	}

	// Resolve automatic selections to explicit years so bookmarks keep the pair.
	if values.Get("year") == "" || values.Get("compare") == "" {
		query := url.Values{"source": sources.Selected}
		query.Set("year", strconv.FormatInt(page.Year, 10))
		query.Set("compare", strconv.FormatInt(page.Compare, 10))
		w.Header().Set("Cache-Control", "no-store")
		http.Redirect(w, r, "/sales-trends?"+query.Encode(), http.StatusFound)
		return
	}

	current := int64(today.Year())
	page.YearToDate = page.Year == current || page.Compare == current
	if page.YearToDate && today.YearDay() == 1 {
		page.Message = "The current year has no elapsed days on January 1."
		render(w, "sales-trends.html", page)
		return
	}

	cutoff := time.December
	day := 31
	if page.YearToDate {
		yesterday := previousReportDay(today)
		cutoff, day = yesterday.Month(), yesterday.Day()
	}
	page.Periods[trendComparison].Through = trendCutoff(int(page.Compare), cutoff, day)
	page.Periods[trendSales].Through = trendCutoff(int(page.Year), cutoff, day)
	rows, err := s.queries.ListMonthlySales(r.Context(), salesdb.ListMonthlySalesParams{
		FirstFrom:     fmt.Sprintf("%04d-01-01", page.Year),
		FirstThrough:  page.Periods[trendSales].Through.Format(time.DateOnly),
		SecondFrom:    fmt.Sprintf("%04d-01-01", page.Compare),
		SecondThrough: page.Periods[trendComparison].Through.Format(time.DateOnly),
		SalesSources:  salesSourcesParam(r, sources.Selected),
	})
	if err == nil {
		err = page.setMonthlySales(rows)
	}
	if err != nil {
		serverError(w, "build_monthly_sales", err)
		return
	}
	render(w, "sales-trends.html", page)
}

// previousReportDay returns yesterday in the caller's reporting calendar.
// Represent the date in UTC so daylight saving cannot move the cutoff.
func previousReportDay(today time.Time) time.Time {
	return time.Date(today.Year(), today.Month(), today.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, -1)
}

// selectTrendYears validates the requested years against visible years in descending
// order. An omitted comparison defaults to the preceding available year when possible.
func selectTrendYears(years []int64, values url.Values, today time.Time) (year, compare int64, err error) {
	current := int64(today.Year())
	defaults := years
	if today.YearDay() == 1 {
		// On January 1 the automatic pair must consist of two completed years.
		for len(defaults) > 0 && defaults[0] >= current {
			defaults = defaults[1:]
		}
	}
	requested := values.Get("year")
	if requested != "" {
		year, err = strconv.ParseInt(requested, 10, 64)
		if err != nil || !slices.Contains(years, year) {
			return 0, 0, errors.New("choose an available sales year")
		}
	} else if today.YearDay() != 1 && slices.Contains(years, current) && slices.Contains(years, current-1) {
		year = current
	} else if len(defaults) != 0 {
		year = defaults[0]
	}

	if requested := values.Get("compare"); requested != "" {
		compare, err = strconv.ParseInt(requested, 10, 64)
		if err != nil || !slices.Contains(years, compare) {
			return 0, 0, errors.New("choose an available comparison year")
		}
		if year == compare {
			return 0, 0, errors.New("choose two different years")
		}
		if year == 0 {
			return 0, 0, errors.New("choose an available sales year")
		}
		return year, compare, nil
	}
	if requested != "" {
		if slices.Contains(years, year-1) {
			return year, year - 1, nil
		}
		for _, candidate := range years {
			if candidate != year {
				return year, candidate, nil
			}
		}
	} else if len(defaults) >= 2 {
		if year == current && slices.Contains(defaults, current-1) {
			return year, current - 1, nil
		}
		return year, defaults[1], nil
	}
	return year, 0, nil
}

// trendCutoff returns the requested calendar day, clamped to the end of the
// month when the comparison year does not have a February 29.
func trendCutoff(year int, month time.Month, day int) time.Time {
	last := time.Date(year, month+1, 0, 0, 0, 0, 0, time.UTC)
	return time.Date(year, month, min(day, last.Day()), 0, 0, 0, 0, time.UTC)
}

// setMonthlySales builds the table and SVG from the same signed cent amounts.
// It returns an error if a period total or a difference cannot fit in int64.
func (page *trendsPage) setMonthlySales(rows []salesdb.ListMonthlySalesRow) error {
	var sales [2][12]int64
	for _, row := range rows {
		series := trendSales
		if row.InvoiceYear == page.Compare {
			series = trendComparison
		}
		sales[series][row.InvoiceMonth-1] = row.NetSales
	}

	const firstMonthX, monthStep, barStep = 145, 63, 21
	for month := time.January; month <= time.December; month++ {
		x := firstMonthX + int(month-1)*monthStep
		result := trendMonth{Name: month.String(), ShortName: month.String()[:3], LabelX: x}
		for i, period := range page.Periods {
			if month > period.Through.Month() {
				continue
			}
			cents := sales[i][month-1]
			if (cents > 0 && period.Total > math.MaxInt64-cents) || (cents < 0 && period.Total < math.MinInt64-cents) {
				return errors.New("sales trends period total exceeds the supported range")
			}
			page.Periods[i].Total += cents
			page.Low = min(page.Low, cents)
			page.High = max(page.High, cents)
			result.Values[i] = trendValue{
				Included: true, Sales: cents, X: x - barStep + i*barStep,
				Partial: month == period.Through.Month() &&
					period.Through.AddDate(0, 0, 1).Month() == month,
			}
		}
		comparison, salesYear := result.Values[trendComparison], result.Values[trendSales]
		if comparison.Included && salesYear.Included {
			change, err := salesDifference(salesYear.Sales, comparison.Sales)
			if err != nil {
				return err
			}
			result.Change = change
			result.Percent = salesChangePercent(change, comparison.Sales)
		}
		page.Months = append(page.Months, result)
	}
	comparisonTotal := page.Periods[trendComparison].Total
	change, err := salesDifference(page.Periods[trendSales].Total, comparisonTotal)
	if err != nil {
		return err
	}
	page.Change = change
	page.Percent = salesChangePercent(change, comparisonTotal)
	page.positionTrendBars()
	return nil
}

// salesDifference returns sales minus comparison in cents, checking for overflow.
func salesDifference(sales, comparison int64) (int64, error) {
	if (comparison < 0 && sales > math.MaxInt64+comparison) ||
		(comparison > 0 && sales < math.MinInt64+comparison) {
		return 0, errors.New("sales trends difference exceeds the supported range")
	}
	return sales - comparison, nil
}

// salesChangePercent formats the change relative to a positive comparison amount.
// It returns an empty string for a zero or negative baseline.
func salesChangePercent(change, comparison int64) string {
	if comparison <= 0 {
		return ""
	}
	return fmt.Sprintf("%+.1f%%", 100*float64(change)/float64(comparison))
}

// positionTrendBars maps signed amounts onto a shared SVG scale around zero.
func (page *trendsPage) positionTrendBars() {
	const bottom, height = 207, 189
	low, span := float64(page.Low), float64(page.High)-float64(page.Low)
	if span == 0 {
		span = 1
	}
	page.ZeroY = bottom + height*low/span
	for i := range page.Months {
		for j := range page.Months[i].Values {
			value := &page.Months[i].Values[j]
			value.Height = math.Abs(float64(value.Sales)) * height / span
			value.Y = page.ZeroY - max(0, float64(value.Sales))*height/span
		}
	}
}
