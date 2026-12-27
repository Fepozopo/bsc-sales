package hotsheet

import (
	"bytes"
	"context"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/Fepozopo/bsc-sales/internal/salesdb"
	"github.com/xuri/excelize/v2"
)

const (
	allProducts   = "All Products"
	stockPriority = "YTD Stock Priority"
	bestSellers   = "Best Sellers"
	mtoSheet      = "MTO"
	forecastData  = "MTO Forecast Data"
)

// Input contains the authorized line's inventory and demand read in one
// database transaction. AsOf anchors the inventory and stockout calculations;
// DemandThrough limits the completed invoice months used by the forecast.
type Input struct {
	AsOf          time.Time
	DemandThrough time.Time
	Items         []salesdb.SkuInventory
	Demand        []salesdb.ListMonthlyInventoryDemandRow
}

// Workbook renders four visible report tabs and a hidden sheet of forecast
// segments. It returns a complete XLSX buffer so a generation error cannot
// start a partial HTTP download.
func Workbook(ctx context.Context, input Input) (*bytes.Buffer, error) {
	book := excelize.NewFile()
	defer func() { _ = book.Close() }()
	// Keep the first sheet visible and the default active tab in Excel.
	if err := book.SetSheetName("Sheet1", allProducts); err != nil {
		return nil, err
	}
	for _, name := range []string{stockPriority, bestSellers, mtoSheet, forecastData} {
		if _, err := book.NewSheet(name); err != nil {
			return nil, err
		}
	}
	styles := sheetStyles{book: book, ids: make(map[styleKey]int)}
	items := slices.Clone(input.Items)
	sort.SliceStable(items, func(i, j int) bool { return items[i].Sku < items[j].Sku })
	elapsed := float64(input.AsOf.Month()-1) + float64(input.AsOf.Day())/float64(monthStart(input.AsOf).AddDate(0, 1, -1).Day())
	if err := writeInventorySheet(ctx, &styles, allProducts, items, elapsed); err != nil {
		return nil, err
	}
	active := slices.DeleteFunc(slices.Clone(items), func(item salesdb.SkuInventory) bool {
		return statusFill(item.Status) != ""
	})
	sort.SliceStable(active, func(i, j int) bool { return mtoYTD(active[i], elapsed) < mtoYTD(active[j], elapsed) })
	if err := writeInventorySheet(ctx, &styles, stockPriority, active, elapsed); err != nil {
		return nil, err
	}
	if err := writeBestSellers(ctx, &styles, items); err != nil {
		return nil, err
	}
	if err := writeMTO(ctx, &styles, input, active); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// Excelize serializes and compresses all finished worksheets into the download.
	return book.WriteToBuffer()
}

const (
	quantityFmt      = "#,##0.###"
	wholeQuantityFmt = "#,##0"
	currencyFmt      = `"$"#,##0.00;("$"#,##0.00)`
	decimalFmt       = "#,##0.0"
	dateFmt          = "mmm d, yyyy"
)

// sheetColumn defines the heading, width, and Excel number format of a column.
type sheetColumn struct {
	name   string
	width  float64
	format string
}

// styleKey identifies a format and fill combination within one workbook.
type styleKey struct {
	fill, format string
	bold         bool
}

// sheetStyles contains the Excelize style IDs already registered in a workbook.
type sheetStyles struct {
	book *excelize.File
	ids  map[styleKey]int
}

// id registers (or reuses) a centered, light-bordered workbook style.
func (s *sheetStyles) id(key styleKey) (int, error) {
	if id, ok := s.ids[key]; ok {
		return id, nil
	}
	style := excelize.Style{Font: &excelize.Font{Bold: key.bold},
		Alignment: &excelize.Alignment{Horizontal: "center", Vertical: "center"}}
	for _, side := range []string{"left", "right", "top", "bottom"} {
		style.Border = append(style.Border, excelize.Border{Type: side, Color: "D0D0D0", Style: 1})
	}
	if key.fill != "" {
		style.Fill = excelize.Fill{Type: "pattern", Pattern: 1, Color: []string{key.fill}}
	}
	if key.format != "" {
		style.CustomNumFmt = &key.format
	}
	id, err := s.book.NewStyle(&style)
	if err == nil {
		s.ids[key] = id
	}
	return id, err
}

// sheetLayout writes headings in row 1 and configures a filter covering the
// entire data range so Excel filtering and sorting preserve whole rows.
func (s *sheetStyles) sheetLayout(sheet string, rowCount int, columns []sheetColumn) error {
	const headerRow = 1
	id, err := s.id(styleKey{fill: "E6E6FA", bold: true})
	if err != nil {
		return err
	}
	headers := make([]any, len(columns))
	for index, column := range columns {
		headers[index] = column.name
		letter, _ := excelize.ColumnNumberToName(index + 1)
		if err := s.book.SetColWidth(sheet, letter, letter, column.width); err != nil {
			return err
		}
	}
	first := address(1, headerRow)
	if err := s.book.SetSheetRow(sheet, first, &headers); err != nil {
		return err
	}
	if err := s.book.SetCellStyle(sheet, first, address(len(columns), headerRow), id); err != nil {
		return err
	}
	if err := s.book.AutoFilter(sheet, first+":"+address(len(columns), headerRow+rowCount), nil); err != nil {
		return err
	}
	// Freeze the header row so column labels stay visible during scrolling.
	return s.book.SetPanes(sheet, &excelize.Panes{
		Freeze: true, YSplit: headerRow, TopLeftCell: address(1, headerRow+1), ActivePane: "bottomLeft",
	})
}

// row writes typed values and applies their reusable formats. Whole quantities
// use an integer format, while fractional quantities retain their precision.
// Overrides tint selected columns independently of the row's status fill.
func (s *sheetStyles) row(sheet string, row int, columns []sheetColumn, values []any, fill string, overrides map[int]string) error {
	if err := s.book.SetSheetRow(sheet, address(1, row), &values); err != nil {
		return err
	}
	for index, column := range columns {
		key := styleKey{fill: fill, format: column.format}
		if column.format == quantityFmt && index < len(values) {
			// Excel can show a bare decimal point when all fractional digits
			// in an optional-decimal format are omitted.
			if quantity, ok := values[index].(float64); ok && quantity == math.Trunc(quantity) {
				key.format = wholeQuantityFmt
			}
		}
		if custom, ok := overrides[index]; ok {
			key.fill = custom
		}
		id, err := s.id(key)
		if err != nil {
			return err
		}
		cell := address(index+1, row)
		if err := s.book.SetCellStyle(sheet, cell, cell, id); err != nil {
			return err
		}
	}
	return nil
}

// address returns an Excel cell address for the bounded column and row indexes.
func address(col, row int) string {
	cell, _ := excelize.CoordinatesToCellName(col, row)
	return cell
}

// units converts a stored thousandth of a unit into sortable Excel units.
func units(quantity int64) float64 { return float64(quantity) / 1000 }

// committed counts both open sales orders and backorders.
func committed(item salesdb.SkuInventory) int64 { return item.OnSalesOrder + item.OnBackorder }

// available counts undated purchase orders as immediately available stock.
func available(item salesdb.SkuInventory) int64 { return item.OnHand + item.OnPo - committed(item) }

// shipped combines Sage's sold units with nonnegative issued units.
func shipped(item salesdb.SkuInventory) int64 { return item.SoldYtd + max(item.IssuedYtd, 0) }

// mtoYTD divides available units by the legacy YTD pace, including commitments.
// An exact zero pace has no finite estimate and sorts last.
func mtoYTD(item salesdb.SkuInventory, elapsed float64) float64 {
	pace := units(shipped(item)+committed(item))/elapsed + 1
	if pace == 0 {
		return math.Inf(1)
	}
	return units(available(item)) / pace
}

// statusFill gives the legacy row shades used for retired and retiring items.
// Those two statuses are also the only exclusions on the priority and MTO tabs.
func statusFill(status string) string {
	switch strings.ToLower(strings.ReplaceAll(strings.TrimSpace(status), " ", "")) {
	case "rundown":
		return "D3D3D3"
	case "discontinued":
		return "A9A9A9"
	}
	return ""
}

const (
	mtoUrgentMonths = 1
	mtoWatchMonths  = 3
)

// mtoFill highlights the legacy one-month and three-month priority bands.
func mtoFill(months float64) string {
	switch {
	case months <= mtoUrgentMonths:
		return "FFCCCC"
	case months <= mtoWatchMonths:
		return "FFFFCC"
	default:
		return "CCFFCC"
	}
}

// writeInventorySheet writes the shared All Products or Stock Priority layout
// using only the supplied inventory rows and the snapshot's YTD elapsed months.
func writeInventorySheet(ctx context.Context, styles *sheetStyles, name string, items []salesdb.SkuInventory, elapsed float64) error {
	columns := []sheetColumn{
		{"Item Code", 24, ""}, {"QTY on Hand", 15, quantityFmt}, {"Total QTY on PO", 18, quantityFmt},
		{"Quantity Committed", 23, quantityFmt}, {"QTY Available", 16, quantityFmt}, {"MTO YTD", 14, decimalFmt},
		{"QTY Shipped YTD", 20, quantityFmt}, {"Class", 25, ""}, {"Status", 16, ""}, {"Season", 14, ""},
		{"Occasion", 20, ""}, {"Description", 38, ""}, {"UPC", 17, ""}, {"Foil", 14, ""}, {"Card Size", 13, ""},
		{"Royalty Code", 18, ""}, {"Dollar Sold YTD", 19, currencyFmt}, {"Inactive", 12, ""},
	}
	if err := styles.sheetLayout(name, len(items), columns); err != nil {
		return err
	}
	for index, item := range items {
		if err := ctx.Err(); err != nil {
			return err
		}
		fill := statusFill(item.Status)
		inactive := "No"
		if item.Inactive != 0 {
			inactive = "Yes"
		}
		mto := mtoYTD(item, elapsed)
		var estimate any = mto
		if math.IsInf(mto, 1) {
			estimate = "No pace"
		}
		values := []any{
			item.Sku, units(item.OnHand), units(item.OnPo), units(committed(item)), units(available(item)), estimate,
			units(shipped(item)), displayClass(item), item.Status, season(item.Occasion), item.Occasion,
			item.Description, item.Upc, item.Foil, item.CardSize, item.RoyaltyCode, float64(item.SalesYtd) / 100, inactive,
		}
		var overrides map[int]string
		if fill == "" && !math.IsInf(mto, 1) {
			overrides = map[int]string{5: mtoFill(mto)}
		}
		if err := styles.row(name, index+2, columns, values, fill, overrides); err != nil {
			return fmt.Errorf("write %s row %d: %w", name, index+2, err)
		}
	}
	return nil
}

// writeBestSellers ranks all snapshot items by shipped YTD units and preserves
// the raw Sage class description used by the legacy Best Sellers tab.
func writeBestSellers(ctx context.Context, styles *sheetStyles, items []salesdb.SkuInventory) error {
	columns := []sheetColumn{
		{"Item Code", 24, ""}, {"Description", 38, ""}, {"Quantity Shipped", 20, quantityFmt}, {"Dollars Sold", 18, currencyFmt},
		{"Quantity on Hand", 21, quantityFmt}, {"Quantity Committed", 23, quantityFmt}, {"Quantity on PO", 20, quantityFmt},
		{"Royalty Code", 18, ""}, {"Class Description", 24, ""}, {"Occasion", 20, ""}, {"Foil Status", 16, ""}, {"Status", 16, ""},
	}
	if err := styles.sheetLayout(bestSellers, len(items), columns); err != nil {
		return err
	}
	sort.SliceStable(items, func(i, j int) bool { return shipped(items[i]) > shipped(items[j]) })
	for index, item := range items {
		if err := ctx.Err(); err != nil {
			return err
		}
		values := []any{
			item.Sku, item.Description, units(shipped(item)), float64(item.SalesYtd) / 100,
			units(item.OnHand), units(committed(item)), units(item.OnPo), item.RoyaltyCode,
			item.ClassDescription, item.Occasion, item.Foil, item.Status,
		}
		if err := styles.row(bestSellers, index+2, columns, values, statusFill(item.Status), nil); err != nil {
			return err
		}
	}
	return nil
}

// displayClass reproduces the merchandising prefixes of the standard workbook.
// Prefix rules are applied in order without changing the stored Sage class.
func displayClass(item salesdb.SkuInventory) string {
	sku := strings.ToUpper(item.Sku)
	prefix := ""
	switch {
	case strings.HasSuffix(sku, "LLB"):
		prefix = "LLB"
	case strings.HasSuffix(sku, "TB"), strings.HasPrefix(sku, "TB"), strings.HasSuffix(sku, "TBB"):
		prefix = "TB"
	case strings.HasSuffix(sku, "WM"):
		prefix = "WM"
	case strings.HasSuffix(sku, "AN"):
		prefix = "AN"
	case strings.HasSuffix(sku, "BN"):
		prefix = "BN"
	case strings.HasSuffix(sku, "TX"):
		prefix = "TX"
	case strings.HasSuffix(sku, "BX"):
		prefix = "BX"
	case strings.HasSuffix(sku, "C"):
		prefix = "Custom"
	case strings.HasSuffix(sku, "B"):
		switch item.ProductLine {
		case "BAS":
			prefix = "Bulk"
		case "2021":
			prefix = "BX"
			if strings.HasPrefix(sku, "FC") {
				prefix = "Bulk"
			}
		case "OAT":
			prefix = "BX"
		}
	}
	label := item.ClassDescription
	if prefix != "" && !strings.HasPrefix(label, prefix+" - ") {
		label = prefix + " - " + label
	}
	return label
}

// season maps commercial occasions to the original workbook's Spring, Winter
// and Everyday windows. Spring takes priority when two tokens are present.
func season(occasion string) string {
	occasion = strings.ToUpper(occasion)
	for _, token := range []string{"EASTER", "FATHER'S DAY", "FATHERS DAY", "GRADUATION", "INDEPENDENCE DAY",
		"MOTHER'S DAY", "MOTHERS DAY", "PASSOVER", "ST PATRICKS DAY", "ST. PATRICK'S DAY", "VALENTINE'S DAY", "VALENTINES DAY"} {
		if strings.Contains(occasion, token) {
			return "Spring"
		}
	}
	for _, token := range []string{"CHRISTMAS", "HALLOWEEN", "HANUKKAH", "HOLIDAY", "THANKSGIVING", "VETERAN'S DAY", "VETERANS DAY"} {
		if strings.Contains(occasion, token) {
			return "Winter"
		}
	}
	return "Everyday"
}
