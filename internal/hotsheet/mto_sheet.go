package hotsheet

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/Fepozopo/bsc-sales/internal/salesdb"
	"github.com/xuri/excelize/v2"
)

const (
	mtoFirstDataRow     = 2
	maxProposedUnits    = 2_147_483_647
	insufficientHistory = "Insufficient history"
	beyondHorizon       = "Not within 24 months"
)

// forecastRow holds the MTO baselines and the shared inputs for the what-if formulas.
type forecastRow struct {
	item           salesdb.SkuInventory
	segments       []forecastSegment
	observations   int
	demand, months float64
	stockout       time.Time
}

// writeMTO writes the baseline forecast and editable PO scenario. Excel
// recalculates from hidden forecast segments.
func writeMTO(ctx context.Context, styles *sheetStyles, input Input, items []salesdb.SkuInventory) error {
	bySKU := make(map[string]map[string]int64)
	for _, row := range input.Demand {
		if bySKU[row.Sku] == nil {
			bySKU[row.Sku] = make(map[string]int64)
		}
		bySKU[row.Sku][row.InvoiceMonth] = row.Shipped
	}
	start := input.AsOf.AddDate(0, 0, 1)
	first, before := InvoiceMonths(input.AsOf, input.InvoiceThrough)
	rows := make([]forecastRow, 0, len(items))
	for _, item := range items {
		if err := ctx.Err(); err != nil {
			return err
		}
		profile, observations := seasonalProfile(item, bySKU[item.Sku], first, before)
		row := forecastRow{item: item, observations: observations}
		if observations >= minHistoryMonths {
			row.segments, _ = forecastWindow(profile, start, horizonMonths)
			_, row.demand = forecastWindow(profile, start, forecastMonths)
		}
		row.months, row.stockout = depletion(row.segments, units(available(item)), input.AsOf)
		rows = append(rows, row)
	}
	sort.Slice(rows, func(i, j int) bool {
		left, right := rows[i], rows[j]
		if left.stockout.IsZero() != right.stockout.IsZero() {
			return !left.stockout.IsZero()
		}
		if left.months != right.months {
			return left.months < right.months
		}
		if left.stockout.IsZero() && (len(left.segments) > 0) != (len(right.segments) > 0) {
			return len(left.segments) > 0
		}
		return left.item.Sku < right.item.Sku
	})

	book := styles.book
	columns := []sheetColumn{
		{"SKU", 23, ""}, {"On Hand", 16, quantityFmt}, {"On PO", 16, quantityFmt}, {"Committed", 17, quantityFmt},
		{"Available", 16, quantityFmt}, {"12-month Forecast Demand", 27, decimalFmt}, {"MTO", 23, decimalFmt},
		{"Stockout Date", 25, dateFmt}, {"Proposed PO Units", 22, wholeQuantityFmt}, {"MTO with Proposed PO", 24, decimalFmt},
		{"Projected Stockout Date", 26, dateFmt}, {"History Coverage (months)", 27, "0"}, {"Class Description", 24, ""},
		{"Season", 15, ""}, {"Occasion", 20, ""}, {"Description", 38, ""}, {"Foil", 14, ""}, {"Card Size", 14, ""},
		{"Scenario Available", 18, quantityFmt}, {"Scenario Segment", 18, "0"},
		{"Scenario Months", 18, decimalFmt}, {"Scenario Date", 18, dateFmt},
	}
	if err := styles.sheetLayout(mtoSheet, len(rows), columns); err != nil {
		return err
	}
	for index, row := range rows {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := writeForecastRow(styles, columns, index+mtoFirstDataRow, row); err != nil {
			return err
		}
	}
	if err := book.SetSheetVisible(forecastData, false); err != nil {
		return err
	}
	if err := book.SetColVisible(mtoSheet, "S:V", false); err != nil {
		return err
	}
	if err := writeScenarios(ctx, book, rows, input.AsOf); err != nil {
		return err
	}
	auto, recalculate := "auto", true
	return book.SetCalcProps(&excelize.CalcPropsOptions{CalcMode: &auto, FullCalcOnLoad: &recalculate})
}

// writeForecastRow keeps estimated dates and months numeric; only unavailable
// estimates use text. The input cell's distinct fill marks it as editable.
func writeForecastRow(styles *sheetStyles, columns []sheetColumn, rowNum int, row forecastRow) error {
	item := row.item
	var demand any
	var mto, date any = row.months, row.stockout
	overrides := map[int]string{8: "FFF2CC"}
	if row.observations >= minHistoryMonths {
		demand = row.demand
	}
	switch {
	case !row.stockout.IsZero():
		overrides[6] = mtoFill(row.months)
	case row.observations < minHistoryMonths:
		mto, date = insufficientHistory, insufficientHistory
	default:
		mto, date = ">24", beyondHorizon
	}
	values := []any{
		item.Sku, units(item.OnHand), units(item.OnPo), units(committed(item)), units(available(item)),
		demand, mto, date, nil, nil, nil, row.observations,
		displayClass(item), season(item.Occasion), item.Occasion, item.Description, item.Foil, item.CardSize,
	}
	return styles.row(mtoSheet, rowNum, columns, values, "", overrides)
}

// writeScenarios streams each item's positive-demand segments to the hidden
// sheet and writes its two scenario formulas on the visible tab. The proposed
// MTO shades update in Excel when the formula result changes.
func writeScenarios(ctx context.Context, book *excelize.File, rows []forecastRow, asOf time.Time) error {
	stream, err := book.NewStreamWriter(forecastData)
	if err != nil {
		return err
	}
	next := 1
	for index, row := range rows {
		if err := ctx.Err(); err != nil {
			return err
		}
		first := next
		for _, segment := range row.segments {
			// Excelize encodes time.Time as a numeric serial for date arithmetic.
			values := []any{segment.fullMonthUnits, segment.cumulative, segment.cumulative + segment.demand,
				segment.elapsed, segment.start, segment.daysInMonth}
			if err := stream.SetRow(address(1, next), values); err != nil {
				return err
			}
			next++
		}
		if err := writeScenarioFormulas(book, asOf, index+mtoFirstDataRow, first, next-1); err != nil {
			return err
		}
	}
	if err := stream.Flush(); err != nil {
		return err
	}
	if len(rows) == 0 {
		return nil
	}
	validation := excelize.NewDataValidation(true)
	lastRow := mtoFirstDataRow + len(rows) - 1
	validation.Sqref = fmt.Sprintf("I%d:I%d", mtoFirstDataRow, lastRow)
	if err := validation.SetRange(0, maxProposedUnits, excelize.DataValidationTypeWhole, excelize.DataValidationOperatorBetween); err != nil {
		return err
	}
	validation.SetError(excelize.DataValidationErrorStyleStop, "Invalid PO quantity", "Enter nonnegative whole units.")
	if err := book.AddDataValidation(mtoSheet, validation); err != nil {
		return err
	}

	// Excel evaluates each expression relative to the first cell in the range.
	// Test for numbers so "Insufficient history" and ">24" stay unshaded.
	cell := fmt.Sprintf("J%d", mtoFirstDataRow)
	bands := []struct {
		expression string
		months     float64
	}{
		{fmt.Sprintf("AND(ISNUMBER(%s),%s<=%d)", cell, cell, mtoUrgentMonths), mtoUrgentMonths},
		{fmt.Sprintf("AND(ISNUMBER(%s),%s>%d,%s<=%d)", cell, cell, mtoUrgentMonths, cell, mtoWatchMonths), mtoWatchMonths},
		{fmt.Sprintf("AND(ISNUMBER(%s),%s>%d)", cell, cell, mtoWatchMonths), mtoWatchMonths + 1},
	}
	rules := make([]excelize.ConditionalFormatOptions, 0, len(bands))
	for _, band := range bands {
		// Register only the fill so the conditional format keeps the MTO number format.
		style, err := book.NewConditionalStyle(&excelize.Style{
			Fill: excelize.Fill{Type: "pattern", Pattern: 1, Color: []string{mtoFill(band.months)}},
		})
		if err != nil {
			return err
		}
		rules = append(rules, excelize.ConditionalFormatOptions{Type: "formula", Format: &style, Criteria: band.expression})
	}
	return book.SetConditionalFormat(mtoSheet, fmt.Sprintf("%s:J%d", cell, lastRow), rules)
}

// writeScenarioFormulas locates the first segment whose cumulative demand
// exhausts the proposed available stock, then interpolates within that month.
// Absolute helper ranges travel with their formulas when Excel sorts the MTO tab.
func writeScenarioFormulas(book *excelize.File, asOf time.Time, row, first, last int) error {
	available := fmt.Sprintf("S%d", row)
	segment := fmt.Sprintf("T%d", row)
	po := fmt.Sprintf("I%d", row)
	// Share the scenario quantity and segment in hidden, sortable row cells.
	if err := book.SetCellFormula(mtoSheet, available, fmt.Sprintf("SUM(E%d,I%d)", row, row)); err != nil {
		return err
	}
	reportDate := fmt.Sprintf("DATE(%d,%d,%d)", asOf.Year(), asOf.Month(), asOf.Day())
	mto, date := fmt.Sprintf("%q", insufficientHistory), fmt.Sprintf("%q", insufficientHistory)
	if first <= last {
		ref := func(col string) string {
			return fmt.Sprintf("'%s'!$%s$%d:$%s$%d", forecastData, col, first, col, last)
		}
		index := fmt.Sprintf("MIN(COUNTIF(%s,\"<\"&(%s))+1,%d)", ref("C"), available, last-first+1)
		if err := book.SetCellFormula(mtoSheet, segment, index); err != nil {
			return err
		}
		lookup := func(col string) string {
			return fmt.Sprintf("INDEX(%s,%s)", ref(col), segment)
		}
		fraction := fmt.Sprintf("((%s-%s)/%s)", available, lookup("B"), lookup("A"))
		months := fmt.Sprintf("U%d", row)
		projected := fmt.Sprintf("V%d", row)
		// Keep the interpolation as numeric formulas independent of the display
		// branches that choose between numbers and explanatory text.
		if err := book.SetCellFormula(mtoSheet, months, fmt.Sprintf("%s+%s", lookup("D"), fraction)); err != nil {
			return err
		}
		if err := book.SetCellFormula(mtoSheet, projected, fmt.Sprintf("%s+INT(ROUND(%s*%s,%d))", lookup("E"), fraction, lookup("F"), stockoutDayDecimals)); err != nil {
			return err
		}
		beyond := fmt.Sprintf("%s>'%s'!$C$%d", available, forecastData, last)
		mto = fmt.Sprintf("IF(%s,\">24\",%s)", beyond, months)
		date = fmt.Sprintf("IF(%s,%q,%s)", beyond, beyondHorizon, projected)
	}
	valid := fmt.Sprintf("IF(LEN(%s)=0,TRUE,AND(ISNUMBER(%s),%s>=0,%s=INT(%s),%s<=%d))",
		po, po, po, po, po, po, maxProposedUnits)
	for _, formula := range []struct{ column, depleted, forecast string }{
		{"J", "0", mto}, {"K", reportDate, date},
	} {
		value := fmt.Sprintf("IFERROR(IF(%s,IF(%s<=0,%s,%s),\"Invalid PO units\"),\"Invalid PO units\")",
			valid, available, formula.depleted, formula.forecast)
		if err := book.SetCellFormula(mtoSheet, fmt.Sprintf("%s%d", formula.column, row), value); err != nil {
			return err
		}
	}
	return nil
}
