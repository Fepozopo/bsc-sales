package hotsheet

import (
	"bytes"
	"math"
	"strconv"
	"testing"
	"time"

	"github.com/Fepozopo/bsc-sales/internal/salesdb"
	"github.com/xuri/excelize/v2"
)

// day parses fixture dates, failing immediately on malformed test data.
func day(t *testing.T, value string) time.Time {
	t.Helper()
	date, err := time.Parse(time.DateOnly, value)
	if err != nil {
		t.Fatal(err)
	}
	return date
}

// TestSeasonalHistory verifies the cutoff, incomplete month exclusions and
// completed zero months before a missing-season fallback.
func TestSeasonalHistory(t *testing.T) {
	for _, tc := range []struct{ snapshot, invoiceThrough, before string }{
		{"2026-04-19", "2026-04-01", "2026-04-01"},
		{"2026-04-19", "2026-03-30", "2026-03-01"},
		{"2026-04-19", "2026-03-31", "2026-04-01"},
		{"2026-03-31", "2026-05-12", "2026-04-01"},
		{"2026-03-30", "2026-05-12", "2026-03-01"},
	} {
		first, before := InvoiceMonths(day(t, tc.snapshot), day(t, tc.invoiceThrough))
		if first.Format(time.DateOnly) != "2021-01-01" || before.Format(time.DateOnly) != tc.before {
			t.Fatalf("snapshot %s with invoice cutoff %s covers %s to before %s; want 2021-01-01 to before %s",
				tc.snapshot, tc.invoiceThrough, first, before, tc.before)
		}
	}
	item := salesdb.SkuInventory{Sku: "BD1001FJ", ProductLine: "2021"}
	history := map[string]int64{"2026-01": 999000, "2026-02": 20000, "2026-04": 999000}
	profile, count := seasonalProfile(item, history, day(t, "2025-01-01"), day(t, "2026-04-01"))
	if count != 2 || profile[time.February-1] != 20 || profile[time.March-1] != 0 || profile[time.January-1] != 10 {
		t.Fatalf("cutoff February shipment and March zero: count=%d profile=%v", count, profile)
	}
	profile, count = seasonalProfile(item, history, day(t, "2026-02-01"), day(t, "2026-03-01"))
	if count != 1 || profile != ([12]float64{}) {
		t.Fatalf("one completed month must not create a forecast: count=%d profile=%v", count, profile)
	}
	profile, count = seasonalProfile(salesdb.SkuInventory{}, map[string]int64{
		"2022-01": 900000, "2023-01": 6000, "2024-01": 12000, "2025-01": 30000,
	}, day(t, "2022-01-01"), day(t, "2025-02-01"))
	if count != 37 || profile[time.January-1] != 20 {
		t.Fatalf("January demand must weight only the three most recent observations: count=%d profile=%v", count, profile)
	}
}

// TestWorkbookScenario checks saved workbook quantities and recalculates the
// PO formulas. Two 31-unit months give one unit a day in July and August.
func TestWorkbookScenario(t *testing.T) {
	input := Input{
		AsOf: day(t, "2026-06-30"), InvoiceThrough: day(t, "2026-06-30"),
		Items: []salesdb.SkuInventory{
			{Sku: "001", OnPo: 10000, SoldYtd: 9000, IssuedYtd: -1000, Upc: "001234", SalesYtd: 333},
			{Sku: "Depleted"},
			{Sku: "Rundown", Status: "Rundown", SoldYtd: 99000},
			{Sku: "No History", OnHand: 15250},
		},
		Demand: []salesdb.ListMonthlyInventoryDemandRow{
			{Sku: "001", InvoiceMonth: "2025-07", Shipped: 31000},
			{Sku: "001", InvoiceMonth: "2025-08", Shipped: 31000},
		},
	}
	buffer, err := Workbook(t.Context(), input)
	if err != nil {
		t.Fatal(err)
	}
	book, err := excelize.OpenReader(bytes.NewReader(buffer.Bytes()), excelize.Options{RawCellValue: true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = book.Close() }()
	if visible, err := book.GetSheetVisible(forecastData); err != nil || visible {
		t.Fatalf("helper sheet must be hidden: %t, %v", visible, err)
	}
	if notes, err := book.GetComments(mtoSheet); err != nil || len(notes) != 0 {
		t.Fatalf("MTO should have no notes; got %d, %v", len(notes), err)
	}
	formats, err := book.GetConditionalFormats(mtoSheet)
	if err != nil {
		t.Fatal(err)
	}
	rules := formats["J2:J4"]
	wantRules := []string{"AND(ISNUMBER(J2),J2<=1)", "AND(ISNUMBER(J2),J2>1,J2<=3)", "AND(ISNUMBER(J2),J2>3)"}
	if len(rules) != len(wantRules) {
		t.Fatalf("proposed MTO column has %d shading rules, want %d", len(rules), len(wantRules))
	}
	for i, rule := range rules {
		if rule.Type != "formula" || rule.Format == nil || rule.Criteria != wantRules[i] {
			t.Fatalf("proposed MTO rule %d = %+v, want a fill with formula %s", i+1, rule, wantRules[i])
		}
	}
	assertCell := func(sheet, cell, want string) {
		t.Helper()
		if got, err := book.GetCellValue(sheet, cell); err != nil || got != want {
			t.Fatalf("%s %s = %q, %v; want %q", sheet, cell, got, err, want)
		}
	}
	assertDate := func(serial, want string) {
		t.Helper()
		number, err := strconv.ParseFloat(serial, 64)
		if err != nil {
			t.Fatalf("expected a numeric Excel date, got %q", serial)
		}
		date, err := excelize.ExcelDateToTime(number, false)
		if err != nil || date.Format(time.DateOnly) != want {
			t.Fatalf("Excel date %q -> %s, %v; want %s", serial, date, err, want)
		}
	}
	assertCell(allProducts, "A2", "001")
	assertCell(allProducts, "M2", "001234")
	assertCell(allProducts, "G2", "9")
	for _, cell := range []struct{ sheet, address, want string }{
		{allProducts, "C2", "10"},
		{allProducts, "B4", "15.25"},
		{bestSellers, "C2", "99"},
		{mtoSheet, "C3", "10"},
	} {
		got, err := book.GetCellValue(cell.sheet, cell.address, excelize.Options{RawCellValue: false})
		if err != nil || got != cell.want {
			t.Fatalf("%s %s displays %q, %v; want %q", cell.sheet, cell.address, got, err, cell.want)
		}
	}
	// Excelize's formatter hides the trailing point even when Excel shows it.
	// Check the saved Excel format as well as the formatted value.
	styleID, err := book.GetCellStyle(allProducts, "C2")
	if err != nil {
		t.Fatal(err)
	}
	style, err := book.GetStyle(styleID)
	if err != nil {
		t.Fatal(err)
	}
	if style.CustomNumFmt == nil || *style.CustomNumFmt != "#,##0" {
		t.Fatalf("whole quantity in C2 must have an Excel format without a decimal point")
	}
	assertCell(bestSellers, "A2", "Rundown")
	assertCell(mtoSheet, "A1", "SKU")
	assertCell(mtoSheet, "A2", "Depleted")
	depleted, _ := book.GetCellValue(mtoSheet, "H2")
	assertDate(depleted, "2026-06-30")
	assertCell(mtoSheet, "A3", "001")
	baseline, _ := book.GetCellValue(mtoSheet, "H3")
	assertDate(baseline, "2026-07-11")
	assertCell(mtoSheet, "A4", "No History")
	assertCell(mtoSheet, "H4", "Insufficient history")
	assertCell(mtoSheet, "A5", "")
	for _, test := range []struct {
		units  any
		date   string
		months float64
	}{
		{nil, "2026-07-11", 10.0 / 31}, {5, "2026-07-16", 15.0 / 31}, {30, "2026-08-10", 1 + 9.0/31},
		{10000, "Not within 24 months", 0}, {-5, "Invalid PO units", 0},
	} {
		if err := book.SetCellValue(mtoSheet, "I3", test.units); err != nil {
			t.Fatal(err)
		}
		value, err := book.CalcCellValue(mtoSheet, "K3", excelize.Options{RawCellValue: true})
		if err != nil {
			t.Fatalf("projected stockout with %v extra units: %v", test.units, err)
		}
		if test.months == 0 {
			if value != test.date {
				t.Fatalf("projected stockout = %q; want %q", value, test.date)
			}
		} else {
			assertDate(value, test.date)
			result, err := book.CalcCellValue(mtoSheet, "J3", excelize.Options{RawCellValue: true})
			months, parseErr := strconv.ParseFloat(result, 64)
			if err != nil || parseErr != nil || math.Abs(months-test.months) > 1e-9 {
				t.Fatalf("scenario MTO for %v units = %q, %v; want %v", test.units, result, err, test.months)
			}
		}
	}
}
