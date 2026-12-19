package sheets

import (
	"context"
	"strings"

	api "google.golang.org/api/sheets/v4"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
	"github.com/carlos-sarmiento/googs/internal/sheetsdimension"
)

type DimensionInput struct {
	registry.MutationInput
	SpreadsheetID     string `json:"spreadsheet_id"`
	Range             string `json:"range,omitempty"`
	Sheet             string `json:"sheet,omitempty"`
	Dimension         string `json:"dimension,omitempty"`
	Start             int64  `json:"start,omitempty"`
	End               int64  `json:"end,omitempty"`
	Count             *int64 `json:"count,omitempty"`
	After             bool   `json:"after,omitempty"`
	InheritFromBefore *bool  `json:"inherit_from_before,omitempty"`
	Pixels            int64  `json:"pixels,omitempty"`
	Auto              bool   `json:"auto,omitempty"`
	PlanOnly          bool   `json:"plan_only,omitempty"`
}

func (in DimensionInput) Validate() error { return required(in.SpreadsheetID) }
func (s *Service) finishRequests(ctx context.Context, a core.Access, id string, mutation registry.MutationInput, requests []*api.Request, plan bool) (*PlannedBatch, error) {
	if plan {
		return &PlannedBatch{SpreadsheetID: id, Requests: requests, Applied: false}, nil
	}

	if len(requests) == 0 {
		return &PlannedBatch{SpreadsheetID: id, Applied: true, Response: &api.BatchUpdateSpreadsheetResponse{SpreadsheetId: id}}, nil
	}

	response, e := s.Batch(ctx, a, BatchInput{MutationInput: mutation, SpreadsheetID: id, Requests: requests})
	if e != nil {
		return nil, e
	}

	return &PlannedBatch{SpreadsheetID: id, Applied: true, Response: response}, nil
}

func (s *Service) dimension(ctx context.Context, a core.Access, in DimensionInput, kind string) (*PlannedBatch, error) {
	if e := in.Validate(); e != nil {
		return nil, core.BeforeEffect(e)
	}

	spec, inherit, e := parseDimensionSpec(in, kind)
	if e != nil {
		return nil, e
	}

	c, e := s.client(ctx, a.Account, true)
	if e != nil {
		return nil, core.BeforeEffect(e)
	}

	book, e := c.Spreadsheets.Get(in.SpreadsheetID).Fields("sheets(properties,tables)").Context(ctx).Do()
	if e != nil {
		return nil, core.BeforeEffect(e)
	}
	var sh *api.Sheet

	if spec.SheetName == "" {
		for _, candidate := range book.Sheets {
			if candidate != nil && candidate.Properties != nil {
				sh = candidate
				break
			}
		}
	} else {
		sh, e = findSheet(book, spec.SheetName)
	}

	if e != nil {
		return nil, core.BeforeEffect(e)
	}

	if sh == nil {
		return nil, core.BeforeEffect(invalid("spreadsheet has no sheet"))
	}
	rng := &api.DimensionRange{SheetId: sh.Properties.SheetId, Dimension: spec.Dimension, StartIndex: spec.StartIndex, EndIndex: spec.EndIndex, ForceSendFields: []string{"SheetId", "StartIndex"}}
	var requests []*api.Request

	switch kind {
	case "delete":
		if e = sheetsdimension.ValidateBounds(spec, sh.Properties); e != nil {
			return nil, core.BeforeEffect(invalid(e.Error()))
		}

		updates, e := sheetsdimension.PlanTableUpdates(sh.Tables, sh.Properties.SheetId, spec)
		if e != nil {
			return nil, core.BeforeEffect(invalid(e.Error()))
		}

		requests = []*api.Request{{DeleteDimension: &api.DeleteDimensionRequest{Range: rng}}}
		for _, u := range updates {
			requests = append(requests, &api.Request{UpdateTable: &api.UpdateTableRequest{Table: &api.Table{TableId: u.TableID, Range: u.After}, Fields: "range"}})
		}
	case "insert":
		requests = []*api.Request{{InsertDimension: &api.InsertDimensionRequest{Range: rng, InheritFromBefore: inherit, ForceSendFields: []string{"InheritFromBefore"}}}}
	default:
		if in.Auto {
			requests = []*api.Request{{AutoResizeDimensions: &api.AutoResizeDimensionsRequest{Dimensions: rng}}}
		} else {
			requests = []*api.Request{{UpdateDimensionProperties: &api.UpdateDimensionPropertiesRequest{Range: rng, Properties: &api.DimensionProperties{PixelSize: in.Pixels}, Fields: "pixelSize"}}}
		}
	}

	return s.finishRequests(ctx, a, in.SpreadsheetID, in.MutationInput, requests, in.PlanOnly)
}

// parseDimensionSpec validates in for kind and returns the target span. Its
// errors are already marked BeforeEffect.
func parseDimensionSpec(in DimensionInput, kind string) (sheetsdimension.DeleteSpec, bool, error) {
	switch kind {
	case "delete":
		return parseDeleteDimensionSpec(in)
	case "insert":
		return parseInsertDimensionSpec(in)
	default:
		return parseResizeDimensionSpec(in, kind)
	}
}

func parseDeleteDimensionSpec(in DimensionInput) (sheetsdimension.DeleteSpec, bool, error) {
	if in.Sheet != "" || in.Count != nil || in.After || in.InheritFromBefore != nil || in.Auto || in.Pixels != 0 {
		return sheetsdimension.DeleteSpec{}, false, core.BeforeEffect(invalid("delete accepts range, dimension, start and end only"))
	}

	spec, e := sheetsdimension.ParseDeleteSpec(in.Range, in.Dimension, in.Start, in.End)
	if e != nil {
		return spec, false, core.BeforeEffect(invalid(e.Error()))
	}

	return spec, false, nil
}

func parseInsertDimensionSpec(in DimensionInput) (sheetsdimension.DeleteSpec, bool, error) {
	var spec sheetsdimension.DeleteSpec

	if in.Range != "" || in.End != 0 || in.Auto || in.Pixels != 0 || in.Start < 1 {
		return spec, false, core.BeforeEffect(invalid("insert requires sheet, dimension and a positive start"))
	}

	if e := required(in.Sheet); e != nil {
		return spec, false, core.BeforeEffect(e)
	}

	count := int64(1)
	if in.Count != nil {
		count = *in.Count
	}

	if count < 1 || count > 1000000 {
		return spec, false, core.BeforeEffect(invalid("count must be 1 through 1000000"))
	}

	dimension := strings.ToUpper(in.Dimension)
	switch dimension {
	case "ROW", "ROWS":
		dimension = "ROWS"
	case "COL", "COLS", "COLUMN", "COLUMNS":
		dimension = "COLUMNS"
	default:
		return spec, false, core.BeforeEffect(invalid("invalid dimension"))
	}

	start := in.Start - 1
	if in.After {
		start++
	}

	inherit := in.After
	if in.InheritFromBefore != nil {
		inherit = *in.InheritFromBefore
	}

	if inherit && start == 0 {
		return spec, false, core.BeforeEffect(invalid("cannot inherit from before the first row or column"))
	}

	if start > 10000000 {
		return spec, false, core.BeforeEffect(invalid("start exceeds spreadsheet limits"))
	}
	spec = sheetsdimension.DeleteSpec{SheetName: in.Sheet, Dimension: dimension, StartIndex: start, EndIndex: start + count}

	return spec, inherit, nil
}

func parseResizeDimensionSpec(in DimensionInput, kind string) (sheetsdimension.DeleteSpec, bool, error) {
	var spec sheetsdimension.DeleteSpec
	if in.Sheet != "" || in.Dimension != "" || in.Start != 0 || in.End != 0 || in.Count != nil || in.After || in.InheritFromBefore != nil {
		return spec, false, core.BeforeEffect(invalid("resize accepts range, auto and pixels only"))
	}

	if in.Auto && in.Pixels != 0 || !in.Auto && in.Pixels <= 0 {
		return spec, false, core.BeforeEffect(invalid("choose auto or positive pixels"))
	}

	var (
		span sheetsdimension.Span
		e    error
	)
	if kind == "ROWS" {
		span, e = sheetsdimension.ParseRows(in.Range, "rows")
	} else {
		span, e = sheetsdimension.ParseColumns(in.Range, "columns")
	}
	spec = sheetsdimension.DeleteSpec{SheetName: span.SheetName, Dimension: kind, StartIndex: span.StartIndex, EndIndex: span.EndIndex}

	if e != nil {
		return spec, false, core.BeforeEffect(invalid(e.Error()))
	}

	return spec, false, nil
}
