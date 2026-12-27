// Package inventory validates and refreshes the latest full Sage inventory snapshot.
package inventory

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Fepozopo/bsc-sales/internal/importer"
	"github.com/Fepozopo/bsc-sales/internal/salesdb"
	"github.com/xuri/excelize/v2"
)

// Snapshot holds the report date, source basename and fully validated item records.
type Snapshot struct {
	ReportDate string
	Filename   string
	Items      []salesdb.SkuInventory
}

// Read validates the single-sheet Sage listing from its item labels through its
// footer before allowing any database changes. Numeric cells use stored decimals.
func Read(ctx context.Context, path string) (Snapshot, error) {
	snapshot := Snapshot{Filename: filepath.Base(path)}
	// Excelize reads worksheet cells as stored, independent of display formatting.
	book, err := excelize.OpenFile(path, excelize.Options{RawCellValue: true})
	if err != nil {
		return Snapshot{}, err
	}
	defer func() { _ = book.Close() }()
	sheets := book.GetSheetList()
	if len(sheets) != 1 {
		return Snapshot{}, errors.New("expected one Sage inventory worksheet")
	}
	rows, err := book.GetRows(sheets[0])
	if err != nil {
		return Snapshot{}, err
	}
	props, err := book.GetWorkbookProps()
	if err != nil {
		return Snapshot{}, err
	}
	date1904 := props.Date1904 != nil && *props.Date1904

	seen := make(map[string]bool)
	var sku string
	for index, row := range rows {
		if err := ctx.Err(); err != nil {
			return Snapshot{}, err
		}
		if index == 0 { // Sage's company and field metadata precedes the item blocks.
			if len(row) == 0 || cell(row, 0) == "" || strings.HasSuffix(cell(row, 0), ":") {
				return Snapshot{}, errors.New("missing Sage inventory report header")
			}
			continue
		}
		if strings.TrimSpace(strings.Join(row, "")) == "" {
			continue
		}
		if snapshot.ReportDate != "" {
			return Snapshot{}, fmt.Errorf("row %d: unexpected data after Sage report footer", index+1)
		}
		switch cell(row, 0) {
		case "Item Code:":
			if sku != "" || cell(row, 1) == "" || strings.TrimSpace(strings.Join(row[2:], "")) != "" {
				return Snapshot{}, fmt.Errorf("row %d: invalid or incomplete item block", index+1)
			}
			sku = cell(row, 1)
			key := strings.ToUpper(sku)
			if seen[key] {
				return Snapshot{}, fmt.Errorf("row %d: duplicate SKU", index+1)
			}
			seen[key] = true
		case "Run Date:":
			if sku != "" || len(snapshot.Items) == 0 {
				return Snapshot{}, fmt.Errorf("row %d: incomplete or empty inventory report", index+1)
			}
			footer, err := labeledValues(row)
			if err != nil || footer["Page:"] == "" {
				return Snapshot{}, fmt.Errorf("row %d: invalid Sage report footer", index+1)
			}
			// I/M Date is the inventory business date; Run Date includes printing time.
			snapshot.ReportDate, err = sageDate(footer["I/M Date:"], date1904)
			if _, runErr := sageDate(footer["Run Date:"], date1904); err != nil || runErr != nil {
				return Snapshot{}, fmt.Errorf("row %d: invalid Sage report date", index+1)
			}
		default:
			if sku == "" {
				return Snapshot{}, fmt.Errorf("row %d: expected an Item Code or report footer", index+1)
			}
			item, err := readItem(row, sku)
			if err != nil {
				return Snapshot{}, fmt.Errorf("row %d: %w", index+1, err)
			}
			snapshot.Items = append(snapshot.Items, item)
			sku = ""
		}
	}
	if snapshot.ReportDate == "" {
		return Snapshot{}, errors.New("missing Sage inventory report footer")
	}
	return snapshot, nil
}

// cell returns a trimmed cell value, treating Excelize's omitted trailing cells as blank.
func cell(row []string, column int) string {
	if column >= len(row) {
		return ""
	}
	return strings.TrimSpace(row[column])
}

// labeledValues reads alternating Sage field labels and values, rejecting a
// shifted layout or a repeated label instead of silently taking the last cell.
func labeledValues(row []string) (map[string]string, error) {
	values := make(map[string]string, len(row)/2)
	for col := 0; col < len(row); col += 2 {
		label := cell(row, col)
		if label == "" && cell(row, col+1) == "" {
			continue
		}
		if _, duplicate := values[label]; duplicate || !strings.HasSuffix(label, ":") {
			return nil, errors.New("invalid or repeated Sage field label")
		}
		values[label] = cell(row, col+1)
	}
	return values, nil
}

// readItem converts one complete labeled value row into the stored snapshot
// representation. Blank optional text is valid; blank numeric cells are errors.
func readItem(row []string, sku string) (salesdb.SkuInventory, error) {
	item := salesdb.SkuInventory{Sku: sku}
	values, err := labeledValues(row)
	if err != nil {
		return item, err
	}
	for _, field := range []struct {
		label string
		dest  *string
	}{
		{"Product Line:", &item.ProductLine}, {"Class Description:", &item.ClassDescription},
		{"Status:", &item.Status}, {"Description:", &item.Description}, {"Occasion:", &item.Occasion},
		{"UPC:", &item.Upc}, {"Foil:", &item.Foil}, {"Card Size:", &item.CardSize}, {"Royalty Code:", &item.RoyaltyCode},
	} {
		value, ok := values[field.label]
		if !ok {
			return item, fmt.Errorf("missing %s field", field.label)
		}
		*field.dest = value
	}
	if item.ProductLine == "" {
		return item, errors.New("missing product line value")
	}
	switch values["Inactive Item:"] {
	case "Yes":
		item.Inactive = 1
	case "No":
	default:
		return item, errors.New("invalid Inactive Item flag: expected Yes or No")
	}
	var reportedAvailable int64
	for _, field := range []struct {
		label string
		scale int
		dest  *int64
	}{
		{"Quantity on Hand:", importer.QuantityScale, &item.OnHand},
		{"Quantity on Purchase Order:", importer.QuantityScale, &item.OnPo},
		{"Quantity on Sales Order:", importer.QuantityScale, &item.OnSalesOrder},
		{"Quantity on Back Order:", importer.QuantityScale, &item.OnBackorder},
		{"Total Quantity Available:", importer.QuantityScale, &reportedAvailable},
		{"Quantity Sold YTD:", importer.QuantityScale, &item.SoldYtd},
		{"Quantity Issued YTD:", importer.QuantityScale, &item.IssuedYtd},
		{"Quantity Sold PY:", importer.QuantityScale, &item.SoldPy},
		{"Quantity Issued PY:", importer.QuantityScale, &item.IssuedPy},
		{"Dollars Sold YTD:", importer.AmountScale, &item.SalesYtd},
		{"Dollars Sold PY:", importer.AmountScale, &item.SalesPy},
	} {
		number, err := importer.ParseScaledInteger(values[field.label], field.scale)
		// Excel supports 15 significant digits. This also keeps sums of the
		// inventory components and comparisons within the SQLite integer range.
		const maxScaled = 999_999_999_999_999
		if err != nil || number < -maxScaled || number > maxScaled {
			return item, fmt.Errorf("invalid numeric value for %s", field.label)
		}
		*field.dest = number
	}
	return item, nil
}

// sageDate accepts a Sage date in text or as an Excel serial, which may include
// a time of day. It returns the canonical business date without the time.
func sageDate(value string, date1904 bool) (string, error) {
	for _, layout := range []string{time.DateOnly, "1/2/2006", "1/2/2006 15:04:05", "1/2/2006 3:04:05 PM"} {
		if date, err := time.Parse(layout, value); err == nil && date.Year() >= 1900 {
			return date.Format(time.DateOnly), nil
		}
	}
	serial, err := strconv.ParseFloat(value, 64)
	if err != nil || !(serial >= 1 && serial < 2958466) || (!date1904 && int(serial) == 60) {
		return "", errors.New("invalid Sage date")
	}
	// Excelize interprets the serial in the workbook's date system.
	date, err := excelize.ExcelDateToTime(float64(int(serial)), date1904)
	if err != nil || date.Year() > 9999 {
		return "", errors.New("report date is outside the supported range")
	}
	return date.Format(time.DateOnly), nil
}
