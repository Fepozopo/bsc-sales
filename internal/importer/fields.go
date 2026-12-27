package importer

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/xuri/excelize/v2"
)

// Canonical field order follows the original layout, with revised fields appended.
var fields = [...]string{
	"ARDivisionNo", "UDF_SALE_SOURCE", "InvoiceNo", "InvoiceDate", "CustomerNo", "SalespersonNo",
	"BillToName", "BillToAddress1", "BillToAddress2", "BillToAddress3", "BillToCity", "BillToState",
	"BillToZipCode", "BillToCountryCode", "ShipToName", "ShipToAddress1", "ShipToAddress2",
	"ShipToAddress3", "ShipToCity", "ShipToState", "ShipToZipCode", "ShipToCountryCode",
	"ItemCode", "ItemCodeDesc", "QuantityShipped", "UnitPrice", "ExtensionAmt",
	"SalesOrderNo", "ApplyToInvoiceNo", "InvoiceType",
}

const (
	salesSource = 1
	invoiceNo   = 2
	invoiceDate = 3
	billName    = 6
	billCountry = 13
	shipCountry = 21
	itemCode    = 22
	quantity    = 24
	salesOrder  = 27
	applyTo     = 28
	invoiceType = 29
	headerSize  = itemCode + len(fields) - salesOrder
)

var fieldIndexes = func() map[string]int {
	indexes := make(map[string]int, len(fields))
	for i, field := range fields {
		indexes[field] = i
	}
	return indexes
}()

// mapping fixes a worksheet's label layout and the value position for each canonical field.
type mapping struct {
	labels  []string
	columns [len(fields)]int
}

// inferMapping reads the first populated row, then applies reviewed value positions.
func inferMapping(row []string, overrides map[string]int) (mapping, error) {
	var m mapping
	positions := make(map[string]int)
	for i := 0; i < len(row); i += 2 {
		label := strings.TrimSpace(row[i])
		if label == "" || positions[label] != 0 {
			return m, errors.New("expected distinct, nonblank labels in alternating columns")
		}
		m.labels = append(m.labels, label)
		positions[label] = i + 2
	}
	used := make(map[int]bool)
	for i, field := range fields {
		col := positions[field]
		if override, ok := overrides[field]; ok {
			col = override
		}
		if col == 0 {
			if i >= salesOrder {
				m.columns[i] = -1
				continue
			}
			return m, fmt.Errorf("required label %s is missing", field)
		}
		if col > 2*len(m.labels) || used[col] {
			return m, fmt.Errorf("value column for %s is outside the layout or already mapped", field)
		}
		m.columns[i] = col - 1
		used[col] = true
	}
	if m.columns[invoiceType] < 0 && (m.columns[salesOrder] >= 0 || m.columns[applyTo] >= 0) {
		return m, errors.New("required label InvoiceType is missing from revised layout")
	}
	return m, nil
}

// proposed returns the canonical, one-based positions for operator review.
func (m mapping) proposed() map[string]int {
	result := make(map[string]int, len(fields))
	for i, field := range fields {
		if m.columns[i] >= 0 {
			result[field] = m.columns[i] + 1
		}
	}
	return result
}

// normalizedLine holds a comparable invoice header and one invoice line.
type normalizedLine struct {
	key              string
	header           string
	bill             string
	line             string
	extension        int64
	blankSource      bool
	blankShipCountry bool
}

// normalize checks the label layout, normalizes invoice values and encodes
// canonical header/line tuples for exact comparison without ambiguous delimiters.
func (m mapping) normalize(row []string, date1904 bool, o Options) (normalizedLine, error) {
	var result normalizedLine
	if (len(row)+1)/2 != len(m.labels) {
		return result, errors.New("label/value pair count differs from the worksheet layout")
	}
	for i, label := range m.labels {
		if strings.TrimSpace(row[2*i]) != label {
			return result, fmt.Errorf("label differs from worksheet layout in column %d", 2*i+1)
		}
	}
	var values [len(fields)]string
	for i, col := range m.columns {
		// Excelize omits a trailing empty value cell.
		if col >= 0 && col < len(row) {
			values[i] = strings.TrimSpace(row[col])
		}
	}
	if m.columns[invoiceType] >= 0 && values[invoiceType] == "" {
		return result, errors.New("InvoiceType is empty")
	}
	for _, i := range []int{fieldIndexes["ARDivisionNo"], invoiceNo, fieldIndexes["CustomerNo"], fieldIndexes["SalespersonNo"], itemCode} {
		if values[i] == "" {
			return result, fmt.Errorf("%s is empty", fields[i])
		}
	}
	date, err := invoiceISODate(values[invoiceDate], date1904)
	if err != nil {
		return result, err
	}
	values[invoiceDate] = date

	for _, i := range []int{billCountry, shipCountry} {
		country := strings.ToUpper(values[i])
		if country == "USA" {
			country = "US"
		}
		if country != "" && ((len(country) != 2 && len(country) != 3) ||
			strings.Trim(country, "ABCDEFGHIJKLMNOPQRSTUVWXYZ") != "") {
			return result, fmt.Errorf("%s must be blank or a two- or three-letter country code", fields[i])
		}
		values[i] = country
	}
	var scaled int64
	for i, scale := range [...]int{o.QuantityScale, o.PriceScale, o.AmountScale} {
		field := quantity + i
		scaled, err = ParseScaledInteger(values[field], scale)
		if err != nil {
			return result, fmt.Errorf("%s: %w", fields[field], err)
		}
		values[field] = strconv.FormatInt(scaled, 10)
	}
	// Compare the revised bill-to separately, so only an entirely blank
	// snapshot can yield to one populated snapshot. Keep the legacy rules.
	var bill string
	if values[invoiceType] != "" {
		snapshot := values[billName : billCountry+1]
		if strings.Join(snapshot, "") != "" {
			encoded, _ := json.Marshal(snapshot)
			bill = string(encoded)
			clear(snapshot)
		}
	}
	// Tuples contain only strings, which encoding/json can always marshal.
	key, _ := json.Marshal([2]string{values[invoiceNo], values[invoiceType]})
	header, _ := json.Marshal(append(values[:itemCode:itemCode], values[salesOrder:]...))
	line, _ := json.Marshal(values[itemCode:salesOrder])
	return normalizedLine{
		key: string(key), header: string(header), bill: bill, line: string(line), extension: scaled,
		blankSource: values[salesSource] == "", blankShipCountry: values[shipCountry] == "",
	}, nil
}

// invoiceISODate accepts an ISO date or a whole Excel serial in the workbook's epoch.
func invoiceISODate(value string, date1904 bool) (string, error) {
	if date, err := time.Parse(time.DateOnly, value); err == nil && date.Year() > 0 {
		return date.Format(time.DateOnly), nil
	}
	serial, err := strconv.Atoi(value)
	if err != nil || serial < 0 || serial > 2958465 || (!date1904 && (serial == 0 || serial == 60)) {
		return "", errors.New("InvoiceDate must be an ISO date or a valid whole Excel date serial")
	}
	// ExcelDateToTime converts the workbook's stored day number using its date system.
	date, err := excelize.ExcelDateToTime(float64(serial), date1904)
	if err != nil || date.Year() > 9999 {
		return "", errors.New("InvoiceDate is outside the supported date range")
	}
	return date.Format(time.DateOnly), nil
}

// ParseScaledInteger parses an exported decimal into an exact int64 without rounding.
// The scale is the number of decimal places stored as part of the integer.
func ParseScaledInteger(value string, scale int) (int64, error) {
	negative := strings.HasPrefix(value, "-")
	if negative || strings.HasPrefix(value, "+") {
		value = value[1:]
	}
	whole, fraction, _ := strings.Cut(value, ".")
	if whole+fraction == "" || strings.Trim(whole+fraction, "0123456789") != "" {
		return 0, errors.New("expected a decimal number")
	}
	fraction = strings.TrimRight(fraction, "0")
	if len(fraction) > scale {
		return 0, errors.New("precision exceeds the configured scale")
	}
	digits := whole + fraction + strings.Repeat("0", scale-len(fraction))
	if digits == "" {
		return 0, nil
	}
	if negative {
		digits = "-" + digits
	}
	number, err := strconv.ParseInt(digits, 10, 64)
	if err != nil {
		return 0, errors.New("scaled value exceeds the SQLite integer range")
	}
	return number, nil
}
