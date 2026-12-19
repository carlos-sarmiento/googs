package sheets

import (
	"context"
	"fmt"
	"strings"

	api "google.golang.org/api/sheets/v4"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/sheetsa1"
	"github.com/carlos-sarmiento/googs/internal/sheetsvalidation"
)

func resolveRange(book *api.Spreadsheet, value string) (*api.GridRange, error) {
	for _, n := range book.NamedRanges {
		if n != nil && n.Name == value && n.Range != nil {
			g := *n.Range
			g.ForceSendFields = append(g.ForceSendFields, "SheetId")

			return &g, nil
		}
	}

	r, e := sheetsa1.Parse(value)
	if e != nil {
		return nil, invalid("invalid A1 or named range: " + value)
	}

	var sheet *api.SheetProperties
	for _, sh := range book.Sheets {
		if sh != nil && sh.Properties != nil && (sh.Properties.Title == r.SheetName || r.SheetName == "" && sheet == nil) {
			sheet = sh.Properties
		}
	}

	if sheet == nil {
		return nil, invalid("range sheet not found: " + value)
	}

	g := &api.GridRange{SheetId: sheet.SheetId, ForceSendFields: []string{"SheetId"}}
	if r.StartRow > 0 {
		g.StartRowIndex = int64(r.StartRow - 1)
		g.EndRowIndex = int64(r.EndRow)
	}

	if r.StartCol > 0 {
		g.StartColumnIndex = int64(r.StartCol - 1)
		g.EndColumnIndex = int64(r.EndCol)
	}

	return g, nil
}

// Resolve the source before writing so invalid names cannot cause partial edits.
func validationSource(ctx context.Context, c *api.Service, id, source string) (*api.Spreadsheet, *api.GridRange, error) {
	if source == "" {
		return nil, nil, nil
	}

	book, e := c.Spreadsheets.Get(id).Fields("sheets(properties,tables),namedRanges").Context(ctx).Do()
	if e != nil {
		return nil, nil, wrapErr(e)
	}
	rng, e := resolveRange(book, source)

	return book, rng, e
}

func postWrite(ctx context.Context, c *api.Service, id, rng string, book *api.Spreadsheet, source *api.GridRange, verify bool) error {
	if source == nil && !verify {
		return nil
	}

	partial := func(message string) error {
		return core.E("partial_failure", 502, "values already written to "+id+" "+rng+"; "+message+"; do not repeat the write")
	}
	if strings.TrimSpace(rng) == "" {
		return partial("provider omitted updated range needed for follow-up")
	}

	if source != nil {
		target, e := resolveRange(book, rng)
		if e != nil {
			return partial("validation destination resolution failed")
		}

		if len(tableSpans(book)) > 0 {
			book, e = c.Spreadsheets.Get(id).Fields("sheets(properties,tables),namedRanges").Context(ctx).Do()
			if e != nil {
				return partial("table validation metadata refresh failed")
			}
		}
		source = boundRange(book, source)
		target = boundRange(book, target)

		requests, e := validationCopyRequests(ctx, c, id, book, source, target, false)
		if e != nil {
			return partial("data validation planning failed: " + e.Error())
		}

		_, e = c.Spreadsheets.BatchUpdate(id, &api.BatchUpdateSpreadsheetRequest{Requests: requests}).Context(ctx).Do()
		if e != nil {
			return partial("data validation copy failed")
		}
	}

	if verify {
		result, e := c.Spreadsheets.Get(id).Ranges(rng).IncludeGridData(true).Fields("sheets(properties(title),data(startRow,startColumn,rowData(values(effectiveValue))))").Context(ctx).Do()
		if e != nil {
			return partial("formula verification failed")
		}
		var errors []string

		for _, sh := range result.Sheets {
			if sh == nil {
				continue
			}

			title := ""
			if sh.Properties != nil {
				title = sh.Properties.Title
			}

			for _, block := range sh.Data {
				if block == nil {
					continue
				}

				for ri, row := range block.RowData {
					if row == nil {
						continue
					}

					for ci, cell := range row.Values {
						if cell != nil && cell.EffectiveValue != nil && cell.EffectiveValue.ErrorValue != nil {
							errors = append(errors, fmt.Sprintf("%s: %s", sheetsa1.FormatCell(title, int(block.StartRow)+ri+1, int(block.StartColumn)+ci+1), cell.EffectiveValue.ErrorValue.Type))
						}
					}
				}
			}
		}

		if len(errors) > 0 {
			return core.E("formula_error", 422, "values already written; formula errors: "+strings.Join(errors, ", "))
		}
	}

	return nil
}

func validationCopyRequests(ctx context.Context, c *api.Service, id string, book *api.Spreadsheet, source, target *api.GridRange, transpose bool) ([]*api.Request, error) {
	spans := tableSpans(book)
	opts := sheetsvalidation.CopyOptions{}

	if _, hasTable := sheetsvalidation.FirstIntersectingSpan(sheetsvalidation.EffectiveCopyDestination(source, target, transpose), spans); hasTable && len(sheetsvalidation.SubtractSpans(source, sheetsvalidation.RelevantSourceSpans(source, spans))) > 0 {
		title := ""

		for _, sh := range book.Sheets {
			if sh != nil && sh.Properties != nil && sh.Properties.SheetId == source.SheetId {
				title = sh.Properties.Title
				break
			}
		}

		result, e := c.Spreadsheets.Get(id).Ranges(sheetsa1.FormatGridRange(title, source)).IncludeGridData(true).Fields("sheets(data(startRow,startColumn,rowData(values(dataValidation))))").Context(ctx).Do()
		if e != nil {
			return nil, wrapErr(e)
		}
		opts.OrdinarySourceValidationKnown = true

		for _, sh := range result.Sheets {
			if sh == nil {
				continue
			}

			for _, block := range sh.Data {
				if block == nil {
					continue
				}

				for ri, row := range block.RowData {
					if row == nil {
						continue
					}

					for ci, cell := range row.Values {
						if cell != nil && cell.DataValidation != nil {
							opts.OrdinaryValidatedCells = append(opts.OrdinaryValidatedCells, sheetsvalidation.CellCoordinate{Row: block.StartRow + int64(ri), Col: block.StartColumn + int64(ci)})
						}
					}
				}
			}
		}
	}

	extra, e := sheetsvalidation.BuildCopyRequests(source, target, transpose, spans, opts)
	if e != nil {
		return nil, wrapErr(e)
	}

	orientation := "NORMAL"
	if transpose {
		orientation = "TRANSPOSE"
	}

	return append([]*api.Request{{CopyPaste: &api.CopyPasteRequest{Source: source, Destination: target, PasteType: "PASTE_DATA_VALIDATION", PasteOrientation: orientation}}}, extra...), nil
}
