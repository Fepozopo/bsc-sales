package importdryrun

import (
	"archive/zip"
	"context"
	"encoding/xml"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/xuri/excelize/v2"
)

const (
	workbookLimit = 4 << 30
	xmlRAMLimit   = 16 << 20
)

// readWorkbook validates the package, then streams all populated worksheets to write.
// Excelize supplies raw cell values and spills large XML parts into private scratch storage.
// Cleanup errors are preserved alongside any read error.
func readWorkbook(
	ctx context.Context, path, scratch string, o Options, baseline bool, report *Report,
	write func(Sheet, int, normalizedLine) error,
) (err error) {
	source := Sheet{File: filepath.Base(path), Baseline: baseline}
	input, err := os.Open(path)
	if err != nil {
		report.addIssue(source, 0, "cannot open workbook")
		return nil
	}
	defer func() {
		if closeErr := input.Close(); closeErr != nil {
			// File errors can include the private input path.
			err = errors.Join(err, errors.New("cannot close workbook input file"))
		}
	}()
	info, err := input.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > workbookLimit {
		report.addIssue(source, 0, "expected a regular workbook file within the size limit")
		return nil
	}
	archive, err := zip.NewReader(input, info.Size())
	if err != nil {
		report.addIssue(source, 0, "invalid XLSX package")
		return nil
	}
	if err := checkWorkbookXML(ctx, archive); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		report.addIssue(source, 0, err.Error())
		return nil
	}
	book, err := excelize.OpenReader(input, excelize.Options{
		RawCellValue: true, UnzipSizeLimit: workbookLimit, UnzipXMLSizeLimit: xmlRAMLimit, TmpDir: scratch,
	})
	if err != nil {
		report.addIssue(source, 0, "cannot read XLSX workbook")
		return nil
	}
	defer func() { err = errors.Join(err, book.Close()) }()
	props, err := book.GetWorkbookProps()
	if err != nil {
		report.addIssue(source, 0, "cannot determine workbook date system")
		return nil
	}
	date1904 := props.Date1904 != nil && *props.Date1904
	if baseline {
		o.ValueColumns = nil
	}
	rowCount := 0
	issuesBefore := report.ErrorCount
	for _, name := range book.GetSheetList() {
		sheet := source
		sheet.Name = name
		if err := readSheet(ctx, book, &sheet, date1904, o, report, write); err != nil {
			return err
		}
		report.Sheets = append(report.Sheets, sheet)
		rowCount += sheet.Rows
	}
	if rowCount == 0 && issuesBefore == report.ErrorCount {
		report.addIssue(source, 0, "workbook contains no invoice rows")
	}
	return nil
}

// readSheet infers mapping from the first populated row and validates all rows.
func readSheet(
	ctx context.Context, book *excelize.File, sheet *Sheet, date1904 bool, o Options, report *Report,
	write func(Sheet, int, normalizedLine) error,
) error {
	// Rows is Excelize's streaming iterator; GetRows would allocate the full sheet.
	rows, err := book.Rows(sheet.Name)
	if err != nil {
		report.addIssue(*sheet, 0, "cannot open worksheet")
		return nil
	}
	defer func() {
		if rows.Close() != nil {
			report.addIssue(*sheet, 0, "cannot close worksheet")
		}
	}()
	var m mapping
	for row := 1; rows.Next(); row++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		cols, err := rows.Columns()
		if err != nil {
			report.addIssue(*sheet, row, "cannot read cells")
			continue
		}
		if len(cols) == 0 {
			continue
		}
		sheet.Rows++
		if sheet.Rows == 1 {
			m, err = inferMapping(cols, o.ValueColumns)
			if err != nil {
				report.addIssue(*sheet, row, err.Error())
			} else {
				sheet.ValueColumns = m.proposed()
			}
		}
		if sheet.ValueColumns == nil {
			continue
		}
		item, err := m.normalize(cols, date1904, o)
		if err != nil {
			report.addIssue(*sheet, row, err.Error())
			continue
		}
		if err := write(*sheet, row, item); err != nil {
			return err
		}
	}
	if rows.Error() != nil {
		report.addIssue(*sheet, 0, "worksheet iterator stopped with an error")
	}
	return nil
}

// checkWorkbookXML checks the size and XML of each package part. Excelize's row
// iterator can treat a decoder failure as end-of-sheet, so a strict preflight
// prevents a malformed or invalid-UTF-8 worksheet from accepting a partial invoice.
func checkWorkbookXML(ctx context.Context, archive *zip.Reader) error {
	var size uint64
	for _, part := range archive.File {
		if part.UncompressedSize64 > workbookLimit-size {
			return errors.New("uncompressed workbook exceeds the size limit")
		}
		size += part.UncompressedSize64
	}
	for _, part := range archive.File {
		if !strings.HasSuffix(part.Name, ".xml") && !strings.HasSuffix(part.Name, ".rels") {
			continue
		}
		if err := checkXMLPart(ctx, part); err != nil {
			return err
		}
	}
	return nil
}

// checkXMLPart streams one OOXML part, rejects formulas in data-only worksheets,
// and returns any XML or decompressor cleanup error.
func checkXMLPart(ctx context.Context, part *zip.File) (err error) {
	reader, err := part.Open()
	if err != nil {
		return errors.New("cannot decompress workbook XML")
	}
	defer func() {
		if closeErr := reader.Close(); closeErr != nil {
			err = errors.Join(err, errors.New("cannot close workbook XML reader"))
		}
	}()
	decoder := xml.NewDecoder(reader)
	worksheet := strings.HasPrefix(part.Name, "xl/worksheets/")
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		token, err := decoder.Token()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return errors.New("malformed workbook XML or invalid UTF-8")
		}
		if start, ok := token.(xml.StartElement); worksheet && ok && start.Name.Local == "f" {
			return errors.New("unexpected formula in data-only worksheet")
		}
	}
}
