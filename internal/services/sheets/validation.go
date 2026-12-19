package sheets

import (
	"context"

	api "google.golang.org/api/sheets/v4"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
	"github.com/carlos-sarmiento/googs/internal/sheetsa1"
	"github.com/carlos-sarmiento/googs/internal/sheetsvalidation"
)

type ValidationInput struct {
	registry.MutationInput
	SpreadsheetID        string                        `json:"spreadsheet_id"`
	Range                string                        `json:"range,omitempty"`
	Request              *api.SetDataValidationRequest `json:"request,omitempty"`
	Type                 string                        `json:"type,omitempty"`
	Values               []string                      `json:"values,omitempty"`
	Strict               bool                          `json:"strict,omitempty"`
	ShowCustomUI         *bool                         `json:"show_custom_ui,omitempty"`
	InputMessage         string                        `json:"input_message,omitempty"`
	FilteredRowsIncluded bool                          `json:"filtered_rows_included,omitempty"`
}

func (in ValidationInput) Validate() error {
	if e := required(in.SpreadsheetID); e != nil {
		return e
	}

	if in.Request == nil {
		return required(in.Range)
	}

	if in.Range != "" && in.Request.Range != nil {
		return invalid("range and request.range are mutually exclusive")
	}

	if in.Range == "" && in.Request.Range == nil {
		return invalid("validation range is required")
	}

	if in.Type != "" || in.Values != nil || in.Strict || in.ShowCustomUI != nil || in.InputMessage != "" || in.FilteredRowsIncluded {
		return invalid("native request and shorthand rule fields are mutually exclusive")
	}

	return nil
}

func tableSpans(book *api.Spreadsheet) []sheetsvalidation.Span {
	var spans []sheetsvalidation.Span

	for _, sh := range book.Sheets {
		if sh == nil || sh.Properties == nil {
			continue
		}

		for _, table := range sh.Tables {
			if table == nil || table.Range == nil {
				continue
			}

			end := table.Range.EndRowIndex
			if table.RowsProperties != nil && table.RowsProperties.FooterColorStyle != nil {
				end--
			}

			if end <= table.Range.StartRowIndex+1 {
				continue
			}

			for _, col := range table.ColumnProperties {
				if col == nil {
					continue
				}

				var rule *api.DataValidationRule
				if col.DataValidationRule != nil && col.DataValidationRule.Condition != nil {
					rule = &api.DataValidationRule{Condition: sheetsvalidation.CloneCondition(col.DataValidationRule.Condition), ShowCustomUi: true}
				}
				spans = append(spans, sheetsvalidation.Span{SheetID: sh.Properties.SheetId, TableID: table.TableId, ColumnIndex: col.ColumnIndex, StartRow: table.Range.StartRowIndex + 1, EndRow: end, StartCol: table.Range.StartColumnIndex + col.ColumnIndex, EndCol: table.Range.StartColumnIndex + col.ColumnIndex + 1, Columns: table.ColumnProperties, Rule: rule})
			}
		}
	}

	return spans
}

func boundRange(book *api.Spreadsheet, g *api.GridRange) *api.GridRange {
	out := *g
	for _, sh := range book.Sheets {
		if sh != nil && sh.Properties != nil && sh.Properties.SheetId == g.SheetId && sh.Properties.GridProperties != nil {
			if out.EndRowIndex == 0 {
				out.EndRowIndex = sh.Properties.GridProperties.RowCount
			}

			if out.EndColumnIndex == 0 {
				out.EndColumnIndex = sh.Properties.GridProperties.ColumnCount
			}

			break
		}
	}

	out.ForceSendFields = append(out.ForceSendFields, "SheetId")

	return &out
}

func (s *Service) validationMutate(ctx context.Context, a core.Access, in ValidationInput, clearRule bool) (*api.BatchUpdateSpreadsheetResponse, error) {
	if e := in.Validate(); e != nil {
		return nil, core.BeforeEffect(e)
	}

	req := in.Request
	if req == nil {
		req = &api.SetDataValidationRequest{FilteredRowsIncluded: in.FilteredRowsIncluded}
		if !clearRule {
			condition, e := sheetsvalidation.BuildCondition(in.Type, in.Values)
			if e != nil {
				return nil, core.BeforeEffect(invalid(e.Error()))
			}

			show := true
			if in.ShowCustomUI != nil {
				show = *in.ShowCustomUI
			}
			req.Rule = &api.DataValidationRule{Condition: condition, Strict: in.Strict, ShowCustomUi: show, InputMessage: in.InputMessage, ForceSendFields: []string{"Strict", "ShowCustomUi"}}
		}
	}

	if clearRule && (req.Rule != nil || in.Type != "" || in.Values != nil || in.Strict || in.ShowCustomUI != nil || in.InputMessage != "") {
		return nil, core.BeforeEffect(invalid("validation.clear does not accept rule fields"))
	}

	if !clearRule && (req.Rule == nil || req.Rule.Condition == nil) {
		return nil, core.BeforeEffect(invalid("validation.set requires a condition"))
	}

	c, e := s.client(ctx, a.Account, true)
	if e != nil {
		return nil, core.BeforeEffect(e)
	}

	book, e := c.Spreadsheets.Get(in.SpreadsheetID).Fields("sheets(properties,tables),namedRanges").Context(ctx).Do()
	if e != nil {
		return nil, core.BeforeEffect(e)
	}

	target := req.Range
	if in.Range != "" {
		target, e = resolveRange(book, in.Range)
		if e != nil {
			return nil, core.BeforeEffect(e)
		}
	}
	target = boundRange(book, target)
	spans := tableSpans(book)

	var tableRequests []*api.Request
	if clearRule {
		tableRequests, e = sheetsvalidation.BuildClearRequests(target, spans)
	} else {
		tableRequests, e = sheetsvalidation.BuildSetRequests(target, spans, req.Rule.Condition)
	}

	if e != nil {
		return nil, core.BeforeEffect(invalid(e.Error()))
	}

	if len(tableRequests) > 0 && !req.FilteredRowsIncluded {
		return nil, core.BeforeEffect(invalid("table-managed validation requires filtered_rows_included"))
	}

	ordinary := []*api.GridRange{target}
	if clearRule || len(tableRequests) > 0 && req.Rule.Condition.Type == "ONE_OF_LIST" {
		ordinary = sheetsvalidation.SubtractSpans(target, spans)
	}

	if !clearRule && len(tableRequests) > 0 && req.Rule.Condition.Type == "ONE_OF_LIST" && (req.Rule.Strict || !req.Rule.ShowCustomUi || req.Rule.InputMessage != "") {
		return nil, core.BeforeEffect(invalid("table dropdowns do not support strict, hidden custom UI, or input_message"))
	}

	requests := append([]*api.Request(nil), tableRequests...)
	for _, rng := range ordinary {
		requests = append(requests, &api.Request{SetDataValidation: &api.SetDataValidationRequest{Range: rng, Rule: req.Rule, FilteredRowsIncluded: req.FilteredRowsIncluded, ForceSendFields: []string{"FilteredRowsIncluded"}}})
	}

	if len(requests) == 0 {
		return &api.BatchUpdateSpreadsheetResponse{SpreadsheetId: in.SpreadsheetID}, nil
	}

	return wrapResult(c.Spreadsheets.BatchUpdate(in.SpreadsheetID, &api.BatchUpdateSpreadsheetRequest{Requests: requests}).Context(ctx).Do())
}

type ValidationReadInput struct {
	registry.AccountInput
	SpreadsheetID string `json:"spreadsheet_id"`
	Range         string `json:"range"`
}

func (in ValidationReadInput) Validate() error { return required(in.SpreadsheetID, in.Range) }

type TableRule struct {
	TableID string                  `json:"table_id"`
	Range   *api.GridRange          `json:"range"`
	Rule    *api.DataValidationRule `json:"rule"`
}
type ValidationReadResult struct {
	SpreadsheetID string                 `json:"spreadsheet_id"`
	Cells         []Cell                 `json:"cells"`
	TableRules    []TableRule            `json:"table_rules"`
	Sheets        []*api.SheetProperties `json:"sheets"`
	Precedence    string                 `json:"precedence"`
}

func (s *Service) ValidationRead(ctx context.Context, a core.Access, in ValidationReadInput) (ValidationReadResult, error) {
	out := ValidationReadResult{SpreadsheetID: in.SpreadsheetID, Cells: []Cell{}, TableRules: []TableRule{}, Sheets: []*api.SheetProperties{}, Precedence: "explicit cell rules override table rules; table ranges are zero-based, end-exclusive"}
	if e := in.Validate(); e != nil {
		return out, e
	}

	c, e := s.client(ctx, a.Account, false)
	if e != nil {
		return out, e
	}

	book, e := c.Spreadsheets.Get(in.SpreadsheetID).Fields("sheets(properties,tables),namedRanges").Context(ctx).Do()
	if e != nil {
		return out, wrapErr(e)
	}

	target, e := resolveRange(book, in.Range)
	if e != nil {
		return out, e
	}
	target = boundRange(book, target)
	title := ""

	for _, sh := range book.Sheets {
		if sh != nil && sh.Properties != nil {
			out.Sheets = append(out.Sheets, sh.Properties)
			if sh.Properties.SheetId == target.SheetId {
				title = sh.Properties.Title
			}
		}
	}

	cells, e := c.Spreadsheets.Get(in.SpreadsheetID).Ranges(sheetsa1.FormatGridRange(title, target)).IncludeGridData(true).Fields("sheets(properties,data(startRow,startColumn,rowData(values(dataValidation))))").Context(ctx).Do()
	if e != nil {
		return out, wrapErr(e)
	}

	for _, sh := range cells.Sheets {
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
					if cell == nil || cell.DataValidation == nil {
						continue
					}
					r, col := block.StartRow+int64(ri), block.StartColumn+int64(ci)
					out.Cells = append(out.Cells, Cell{SheetID: target.SheetId, Sheet: title, Row: r, Col: col, Anchor: sheetsa1.FormatCell(title, int(r+1), int(col+1)), Data: cell})
				}
			}
		}
	}

	for _, span := range tableSpans(book) {
		if span.Rule == nil || span.SheetID != target.SheetId {
			continue
		}

		r0, r1, ok := sheetsvalidation.IntersectGridIndexes(span.StartRow, span.EndRow, target.StartRowIndex, target.EndRowIndex)
		if !ok {
			continue
		}

		c0, c1, ok := sheetsvalidation.IntersectGridIndexes(span.StartCol, span.EndCol, target.StartColumnIndex, target.EndColumnIndex)
		if !ok {
			continue
		}

		out.TableRules = append(out.TableRules, TableRule{TableID: span.TableID, Rule: span.Rule, Range: &api.GridRange{SheetId: span.SheetID, StartRowIndex: r0, EndRowIndex: r1, StartColumnIndex: c0, EndColumnIndex: c1, ForceSendFields: []string{"SheetId", "StartRowIndex", "StartColumnIndex"}}})
	}

	return out, nil
}
