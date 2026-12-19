package sheets

import (
	"context"
	"strings"

	api "google.golang.org/api/sheets/v4"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
)

// RequestInput keeps provider request types explicit in discovery. These typed
// operations complement the A1/value conveniences; they do not parse CLI flags.
type RequestInput[T any] struct {
	registry.MutationInput
	SpreadsheetID string `json:"spreadsheet_id"`
	Request       *T     `json:"request,omitempty"`
	Range         string `json:"range,omitempty"`
	PlanOnly      bool   `json:"plan_only,omitempty"`
	Sheet         string `json:"sheet,omitempty"`
	NameOrID      string `json:"name_or_id,omitempty"`
	All           bool   `json:"all,omitempty"`
	DiscardData   bool   `json:"discard_data,omitempty"`
	To            *int64 `json:"to,omitempty"`
}

func (in RequestInput[T]) Validate() error {
	if e := required(in.SpreadsheetID); e != nil {
		return e
	}

	if in.Request == nil && in.Range == "" && in.Sheet == "" && in.NameOrID == "" && !in.All {
		return invalid("request is required")
	}

	return nil
}

func addRequest[T any](r *registry.Registry, s *Service, id, effect, description string, makeRequest func(*T) *api.Request) error {
	return wrapErr(registry.Add(r, s.descriptor(id, "", effect, description+" Set plan_only to return requests without changing Google; collect planned requests and submit them together using sheets_batch_request for one atomic mutation. Planning results are replayable with their mutation request ID."), func(ctx context.Context, a core.Access, in RequestInput[T]) (*PlannedBatch, error) {
		if e := in.Validate(); e != nil {
			return nil, core.BeforeEffect(e)
		}

		if in.Request == nil {
			in.Request = new(T)
		}

		if id == "sheets.validation.clear" {
			if v, ok := any(in.Request).(*api.SetDataValidationRequest); ok && v.Rule != nil {
				return nil, core.BeforeEffect(invalid("validation.clear does not accept a rule"))
			}
		}

		req := makeRequest(in.Request)
		if strings.HasPrefix(id, "sheets.datasource.") {
			if e := s.checkDataSource(ctx, a, in.SpreadsheetID, req); e != nil {
				return nil, core.BeforeEffect(e)
			}
		}

		if e := normalizeRequest(id, req); e != nil {
			return nil, core.BeforeEffect(e)
		}

		if in.Range != "" {
			setter, e := rangeSetter(req)
			if e != nil {
				return nil, core.BeforeEffect(e)
			}

			c, e := s.client(ctx, a.Account, true)
			if e != nil {
				return nil, core.BeforeEffect(e)
			}

			_, rng, e := validationSource(ctx, c, in.SpreadsheetID, in.Range)
			if e != nil {
				return nil, core.BeforeEffect(e)
			}

			setter(rng)
		}

		if id == "sheets.named-ranges.update" && in.Range != "" {
			fields := strings.Split(req.UpdateNamedRange.Fields, ",")
			has := false

			for _, f := range fields {
				if strings.TrimSpace(f) == "range" {
					has = true
				}
			}

			if !has {
				if req.UpdateNamedRange.Fields != "" {
					req.UpdateNamedRange.Fields += ","
				}
				req.UpdateNamedRange.Fields += "range"
			}
		}

		if req.FindReplace != nil && in.Sheet == "" && req.FindReplace.Range == nil && req.FindReplace.SheetId == 0 {
			explicit := false

			for _, f := range req.FindReplace.ForceSendFields {
				if f == "SheetId" {
					explicit = true
				}
			}

			if !explicit {
				req.FindReplace.AllSheets = true
			}
		}

		requests, e := s.selectRequests(ctx, a, in.SpreadsheetID, id, selection{Sheet: in.Sheet, NameOrID: in.NameOrID, All: in.All, DiscardData: in.DiscardData, To: in.To}, req)
		if e != nil {
			return nil, core.BeforeEffect(e)
		}

		if in.PlanOnly {
			return &PlannedBatch{SpreadsheetID: in.SpreadsheetID, Requests: requests, Applied: false}, nil
		}

		if len(requests) == 0 {
			return &PlannedBatch{SpreadsheetID: in.SpreadsheetID, Applied: true, Response: &api.BatchUpdateSpreadsheetResponse{SpreadsheetId: in.SpreadsheetID}}, nil
		}

		response, e := s.Batch(ctx, a, BatchInput{MutationInput: in.MutationInput, SpreadsheetID: in.SpreadsheetID, Requests: requests})
		if e != nil {
			return nil, e
		}

		return &PlannedBatch{SpreadsheetID: in.SpreadsheetID, Response: response, Applied: true}, nil
	}))
}

func (s *Service) registerOperations(r *registry.Registry) error {
	adds := []func() error{
		func() error {
			return addRequest(r, s, "sheets.add-tab", "write", "Add a sheet with native sheet properties.", func(v *api.AddSheetRequest) *api.Request { return &api.Request{AddSheet: v} })
		},
		func() error {
			return addRequest(r, s, "sheets.delete-tab", "destructive", "Delete the sheet selected by its numeric sheet ID.", func(v *api.DeleteSheetRequest) *api.Request { return &api.Request{DeleteSheet: v} })
		},
		func() error {
			return addRequest(r, s, "sheets.duplicate-tab", "write", "Duplicate a sheet with a new title and optional insertion index.", func(v *api.DuplicateSheetRequest) *api.Request { return &api.Request{DuplicateSheet: v} })
		},
		func() error {
			return addRequest(r, s, "sheets.rename-tab", "write", "Update sheet properties using an explicit fields mask; use title to rename.", func(v *api.UpdateSheetPropertiesRequest) *api.Request { return &api.Request{UpdateSheetProperties: v} })
		},
		func() error {
			return addRequest(r, s, "sheets.reorder-tab", "write", "Update a sheet's index using a native properties field mask.", func(v *api.UpdateSheetPropertiesRequest) *api.Request { return &api.Request{UpdateSheetProperties: v} })
		},
		func() error {
			return addRequest(r, s, "sheets.freeze", "write", "Set frozen row or column counts through gridProperties and a fields mask.", func(v *api.UpdateSheetPropertiesRequest) *api.Request { return &api.Request{UpdateSheetProperties: v} })
		},
		func() error {
			return registry.Add(r, s.descriptor("sheets.insert", "", "write", "Insert rows or columns using one-based positions and explicit inheritance, with optional plan_only composition."), func(ctx context.Context, a core.Access, in DimensionInput) (*PlannedBatch, error) {
				return s.dimension(ctx, a, in, "insert")
			})
		},
		func() error {
			return registry.Add(r, s.descriptor("sheets.delete-dimension", "", "destructive", "Delete dimensions and adjust intersecting table ranges atomically."), func(ctx context.Context, a core.Access, in DimensionInput) (*PlannedBatch, error) {
				return s.dimension(ctx, a, in, "delete")
			})
		},
		func() error {
			return registry.Add(r, s.descriptor("sheets.copy-paste", "", "write", "Copy and tile A1 or native grid ranges, including table dropdown validation, in one atomic batch."), s.CopyPaste)
		},
		func() error {
			return addRequest(r, s, "sheets.merge", "write", "Merge cells with an explicit grid range and merge type.", func(v *api.MergeCellsRequest) *api.Request { return &api.Request{MergeCells: v} })
		},
		func() error {
			return addRequest(r, s, "sheets.unmerge", "write", "Unmerge cells in an explicit grid range.", func(v *api.UnmergeCellsRequest) *api.Request { return &api.Request{UnmergeCells: v} })
		},
		func() error {
			return addRequest(r, s, "sheets.format", "write", "Apply cell formatting with a native cell object and fields mask.", func(v *api.RepeatCellRequest) *api.Request { return &api.Request{RepeatCell: v} })
		},
		func() error {
			return addRequest(r, s, "sheets.number-format", "write", "Apply userEnteredFormat.numberFormat with a native cell fields mask.", func(v *api.RepeatCellRequest) *api.Request { return &api.Request{RepeatCell: v} })
		},
		func() error {
			return registry.Add(r, s.descriptor("sheets.update-note", "", "write", "Apply or clear notes using text or an owned UTF-8 upload, with optional plan_only composition."), s.Note)
		},
		func() error {
			return addRequest(r, s, "sheets.find-replace", "write", "Find and replace values using native range, regex and formula controls.", func(v *api.FindReplaceRequest) *api.Request { return &api.Request{FindReplace: v} })
		},
		func() error {
			return addRequest(r, s, "sheets.filter.set", "write", "Set a basic filter with criteria and sort specifications.", func(v *api.SetBasicFilterRequest) *api.Request { return &api.Request{SetBasicFilter: v} })
		},
		func() error {
			return addRequest(r, s, "sheets.named-ranges.add", "write", "Create a named range.", func(v *api.AddNamedRangeRequest) *api.Request { return &api.Request{AddNamedRange: v} })
		},
		func() error {
			return addRequest(r, s, "sheets.named-ranges.update", "write", "Update a named range by ID and fields mask.", func(v *api.UpdateNamedRangeRequest) *api.Request { return &api.Request{UpdateNamedRange: v} })
		},
		func() error {
			return addRequest(r, s, "sheets.named-ranges.delete", "destructive", "Delete a named range by ID.", func(v *api.DeleteNamedRangeRequest) *api.Request { return &api.Request{DeleteNamedRange: v} })
		},
		func() error {
			return registry.Add(r, s.descriptor("sheets.chart.create", "", "write", "Create charts from native specs or owned JSON uploads, resolving source sheet IDs and A1 anchor placement; supports plan_only."), s.ChartCreate)
		},
		func() error {
			return addRequest(r, s, "sheets.chart.update", "write", "Update an existing chart's specification.", func(v *api.UpdateChartSpecRequest) *api.Request { return &api.Request{UpdateChartSpec: v} })
		},
		func() error {
			return addRequest(r, s, "sheets.chart.delete", "destructive", "Delete an embedded chart by object ID.", func(v *api.DeleteEmbeddedObjectRequest) *api.Request { return &api.Request{DeleteEmbeddedObject: v} })
		},
		func() error {
			return addRequest(r, s, "sheets.conditional-format.add", "write", "Add a conditional formatting rule at a specified index.", func(v *api.AddConditionalFormatRuleRequest) *api.Request {
				return &api.Request{AddConditionalFormatRule: v}
			})
		},
		func() error {
			return addRequest(r, s, "sheets.conditional-format.clear", "destructive", "Delete a conditional formatting rule by sheet and index.", func(v *api.DeleteConditionalFormatRuleRequest) *api.Request {
				return &api.Request{DeleteConditionalFormatRule: v}
			})
		},
		func() error {
			return addRequest(r, s, "sheets.banding.set", "write", "Add row or column banding to a grid range.", func(v *api.AddBandingRequest) *api.Request { return &api.Request{AddBanding: v} })
		},
		func() error {
			return addRequest(r, s, "sheets.banding.clear", "destructive", "Delete a banded range by ID.", func(v *api.DeleteBandingRequest) *api.Request { return &api.Request{DeleteBanding: v} })
		},
		func() error {
			return registry.Add(r, s.descriptor("sheets.validation.set", "", "write", "Set cell or table dropdown validation using a typed request or native range and condition fields."), func(ctx context.Context, a core.Access, in ValidationInput) (*api.BatchUpdateSpreadsheetResponse, error) {
				return s.validationMutate(ctx, a, in, false)
			})
		},
		func() error {
			return addRequest(r, s, "sheets.datasource.add", "write", "Add a data source with its native source specification.", func(v *api.AddDataSourceRequest) *api.Request { return &api.Request{AddDataSource: v} })
		},
		func() error {
			return addRequest(r, s, "sheets.datasource.update", "write", "Update a data source with a native fields mask.", func(v *api.UpdateDataSourceRequest) *api.Request { return &api.Request{UpdateDataSource: v} })
		},
		func() error {
			return addRequest(r, s, "sheets.datasource.delete", "destructive", "Delete a data source by ID.", func(v *api.DeleteDataSourceRequest) *api.Request { return &api.Request{DeleteDataSource: v} })
		},
		func() error {
			return addRequest(r, s, "sheets.datasource.refresh", "write", "Refresh data source objects with native force controls.", func(v *api.RefreshDataSourceRequest) *api.Request { return &api.Request{RefreshDataSource: v} })
		},
		func() error {
			return addRequest(r, s, "sheets.table.create", "write", "Create a native Sheets table with column properties.", func(v *api.AddTableRequest) *api.Request { return &api.Request{AddTable: v} })
		},
		func() error {
			return addRequest(r, s, "sheets.table.delete", "destructive", "Delete a native Sheets table.", func(v *api.DeleteTableRequest) *api.Request { return &api.Request{DeleteTable: v} })
		},
	}
	for _, add := range adds {
		if e := add(); e != nil {
			return e
		}
	}

	return s.registerInspection(r)
}

// A top-level A1/named range replaces only a missing native grid range. Explicit
// native fields remain available for operations needing several distinct ranges.
func rangeSetter(r *api.Request) (func(*api.GridRange), error) {
	var target **api.GridRange

	switch {
	case r.AddConditionalFormatRule != nil:
		if r.AddConditionalFormatRule.Rule == nil {
			r.AddConditionalFormatRule.Rule = &api.ConditionalFormatRule{}
		}

		if len(r.AddConditionalFormatRule.Rule.Ranges) > 0 {
			return nil, invalid("range conflicts with request.rule.ranges")
		}

		return func(g *api.GridRange) { r.AddConditionalFormatRule.Rule.Ranges = []*api.GridRange{g} }, nil
	case r.MergeCells != nil:
		target = &r.MergeCells.Range
	case r.UnmergeCells != nil:
		target = &r.UnmergeCells.Range
	case r.RepeatCell != nil:
		target = &r.RepeatCell.Range
	case r.SetDataValidation != nil:
		target = &r.SetDataValidation.Range
	case r.SetBasicFilter != nil:
		if r.SetBasicFilter.Filter == nil {
			r.SetBasicFilter.Filter = &api.BasicFilter{}
		}
		target = &r.SetBasicFilter.Filter.Range
	case r.AddNamedRange != nil:
		if r.AddNamedRange.NamedRange == nil {
			r.AddNamedRange.NamedRange = &api.NamedRange{}
		}
		target = &r.AddNamedRange.NamedRange.Range
	case r.UpdateNamedRange != nil:
		if r.UpdateNamedRange.NamedRange == nil {
			r.UpdateNamedRange.NamedRange = &api.NamedRange{}
		}
		target = &r.UpdateNamedRange.NamedRange.Range
	case r.AddTable != nil:
		if r.AddTable.Table == nil {
			r.AddTable.Table = &api.Table{}
		}
		target = &r.AddTable.Table.Range
	case r.AddBanding != nil:
		if r.AddBanding.BandedRange == nil {
			r.AddBanding.BandedRange = &api.BandedRange{}
		}
		target = &r.AddBanding.BandedRange.Range
	default:
		return nil, invalid("range shorthand is not supported by this operation; use the native request fields")
	}

	if *target != nil {
		return nil, invalid("range shorthand and native grid range are mutually exclusive")
	}

	return func(g *api.GridRange) { *target = g }, nil
}
