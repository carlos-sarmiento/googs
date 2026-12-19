package sheets

import (
	"context"
	"strconv"

	api "google.golang.org/api/sheets/v4"

	"github.com/carlos-sarmiento/googs/internal/core"
)

type selection struct {
	Sheet, NameOrID  string
	All, DiscardData bool
	To               *int64
}

func findSheet(book *api.Spreadsheet, selector string) (*api.Sheet, error) {
	for _, sh := range book.Sheets {
		if sh != nil && sh.Properties != nil && (sh.Properties.Title == selector || strconv.FormatInt(sh.Properties.SheetId, 10) == selector) {
			return sh, nil
		}
	}

	return nil, invalid("sheet not found: " + selector)
}

func (s *Service) selectRequests(ctx context.Context, a core.Access, spreadsheet, id string, sel selection, req *api.Request) ([]*api.Request, error) {
	if sel.All && id != "sheets.banding.clear" && id != "sheets.conditional-format.clear" {
		return nil, invalid("all is only valid for banding or conditional-format clear")
	}

	if sel.DiscardData && id != "sheets.table.delete" {
		return nil, invalid("discard_data is only valid for table.delete")
	}

	if id == "sheets.table.delete" && !sel.DiscardData {
		return nil, invalid("table.delete requires discard_data:true because table cells are deleted")
	}

	if sel.To != nil && id != "sheets.reorder-tab" {
		return nil, invalid("to is only valid for reorder-tab")
	}

	defaultSheet := false
	if id == "sheets.freeze" && sel.Sheet == "" && req.UpdateSheetProperties.Properties.SheetId == 0 {
		defaultSheet = true

		for _, field := range req.UpdateSheetProperties.Properties.ForceSendFields {
			if field == "SheetId" {
				defaultSheet = false
			}
		}
	}

	if sel.Sheet == "" && sel.NameOrID == "" && !sel.All && !defaultSheet && sel.To == nil {
		return []*api.Request{req}, nil
	}

	c, e := s.client(ctx, a.Account, true)
	if e != nil {
		return nil, e
	}

	book, e := c.Spreadsheets.Get(spreadsheet).Fields("sheets(properties,tables,bandedRanges,conditionalFormats),namedRanges").Context(ctx).Do()
	if e != nil {
		return nil, wrapErr(e)
	}

	if defaultSheet {
		for _, candidate := range book.Sheets {
			if candidate != nil && candidate.Properties != nil {
				sel.Sheet = candidate.Properties.Title
				break
			}
		}

		if sel.Sheet == "" {
			return nil, invalid("spreadsheet has no sheets")
		}
	}

	if sel.To != nil && sel.Sheet == "" {
		sel.Sheet = strconv.FormatInt(req.UpdateSheetProperties.Properties.SheetId, 10)
	}

	if sel.NameOrID != "" {
		if e := applyNameOrIDSelector(book, id, sel, req); e != nil {
			return nil, e
		}
	}

	if sel.Sheet != "" || sel.All {
		return applySheetSelector(book, sel, req)
	}

	return []*api.Request{req}, nil
}

// applyNameOrIDSelector resolves sel.NameOrID in book and writes the matching
// named range or table ID into req.
func applyNameOrIDSelector(book *api.Spreadsheet, id string, sel selection, req *api.Request) error {
	switch id {
	case "sheets.named-ranges.delete", "sheets.named-ranges.update":
		var found *api.NamedRange

		for _, n := range book.NamedRanges {
			if n == nil {
				continue
			}

			if n.NamedRangeId == sel.NameOrID {
				found = n
				break
			}

			if n.Name == sel.NameOrID {
				found = n
			}
		}

		if found == nil {
			return core.E("not_found", 404, "named range not found")
		}

		if req.DeleteNamedRange != nil {
			if req.DeleteNamedRange.NamedRangeId != "" && req.DeleteNamedRange.NamedRangeId != found.NamedRangeId {
				return invalid("conflicting named range selectors")
			}
			req.DeleteNamedRange.NamedRangeId = found.NamedRangeId
		}

		if req.UpdateNamedRange != nil {
			if req.UpdateNamedRange.NamedRange == nil {
				req.UpdateNamedRange.NamedRange = &api.NamedRange{}
			}

			if req.UpdateNamedRange.NamedRange.NamedRangeId != "" && req.UpdateNamedRange.NamedRange.NamedRangeId != found.NamedRangeId {
				return invalid("conflicting named range selectors")
			}
			req.UpdateNamedRange.NamedRange.NamedRangeId = found.NamedRangeId
		}
	case "sheets.table.delete":
		table, _, e := findTable(book, sel.NameOrID)
		if e != nil {
			return e
		}

		if req.DeleteTable.TableId != "" && req.DeleteTable.TableId != table.TableId {
			return invalid("conflicting table selectors")
		}
		req.DeleteTable.TableId = table.TableId
	default:
		return invalid("name_or_id is not supported by this operation")
	}

	return nil
}

// applySheetSelector resolves sel.Sheet in book and writes the sheet ID into
// req, expanding all-selectors into one request per matching object.
func applySheetSelector(book *api.Spreadsheet, sel selection, req *api.Request) ([]*api.Request, error) {
	if sel.Sheet == "" {
		return nil, invalid("sheet is required with all")
	}

	sh, e := findSheet(book, sel.Sheet)
	if e != nil {
		return nil, e
	}
	sid := sh.Properties.SheetId

	if sel.To != nil {
		if *sel.To < 0 || *sel.To >= int64(len(book.Sheets)) {
			return nil, invalid("to is outside the sheet index range")
		}

		p := req.UpdateSheetProperties.Properties
		for _, f := range p.ForceSendFields {
			if f == "Index" {
				return nil, invalid("to conflicts with native properties.index")
			}
		}

		if p.Index != 0 {
			return nil, invalid("to conflicts with native properties.index")
		}

		p.Index = *sel.To
		if *sel.To > sh.Properties.Index {
			p.Index++
		}

		p.ForceSendFields = append(p.ForceSendFields, "Index")
	}

	switch {
	case req.DeleteSheet != nil:
		if e := rejectConflictingSheetID(req.DeleteSheet.SheetId, req.DeleteSheet.ForceSendFields, "SheetId", sid); e != nil {
			return nil, e
		}
		req.DeleteSheet.SheetId = sid
		req.DeleteSheet.ForceSendFields = append(req.DeleteSheet.ForceSendFields, "SheetId")
	case req.DuplicateSheet != nil:
		if e := rejectConflictingSheetID(req.DuplicateSheet.SourceSheetId, req.DuplicateSheet.ForceSendFields, "SourceSheetId", sid); e != nil {
			return nil, e
		}
		req.DuplicateSheet.SourceSheetId = sid
		req.DuplicateSheet.ForceSendFields = append(req.DuplicateSheet.ForceSendFields, "SourceSheetId")
	case req.UpdateSheetProperties != nil:
		if req.UpdateSheetProperties.Properties == nil {
			req.UpdateSheetProperties.Properties = &api.SheetProperties{}
		}

		if e := rejectConflictingSheetID(req.UpdateSheetProperties.Properties.SheetId, req.UpdateSheetProperties.Properties.ForceSendFields, "SheetId", sid); e != nil {
			return nil, e
		}
		req.UpdateSheetProperties.Properties.SheetId = sid
		req.UpdateSheetProperties.Properties.ForceSendFields = append(req.UpdateSheetProperties.Properties.ForceSendFields, "SheetId")
	case req.FindReplace != nil:
		if req.FindReplace.AllSheets || req.FindReplace.Range != nil {
			return nil, invalid("sheet conflicts with allSheets or range")
		}

		if e := rejectConflictingSheetID(req.FindReplace.SheetId, req.FindReplace.ForceSendFields, "SheetId", sid); e != nil {
			return nil, e
		}
		req.FindReplace.SheetId = sid
		req.FindReplace.ForceSendFields = append(req.FindReplace.ForceSendFields, "SheetId")
	case req.InsertDimension != nil:
		if req.InsertDimension.Range == nil {
			return nil, invalid("request.range is required")
		}
		req.InsertDimension.Range.SheetId = sid
		req.InsertDimension.Range.ForceSendFields = append(req.InsertDimension.Range.ForceSendFields, "SheetId")
	case req.AddChart != nil:
		if req.AddChart.Chart == nil {
			req.AddChart.Chart = &api.EmbeddedChart{}
		}

		if req.AddChart.Chart.Position == nil {
			req.AddChart.Chart.Position = &api.EmbeddedObjectPosition{}
		}

		pos := req.AddChart.Chart.Position
		if pos.NewSheet {
			return nil, invalid("sheet conflicts with newSheet chart placement")
		}

		if pos.OverlayPosition == nil {
			pos.OverlayPosition = &api.OverlayPosition{}
		}

		if pos.OverlayPosition.AnchorCell == nil {
			pos.OverlayPosition.AnchorCell = &api.GridCoordinate{}
		}
		pos.OverlayPosition.AnchorCell.SheetId = sid
		pos.OverlayPosition.AnchorCell.ForceSendFields = append(pos.OverlayPosition.AnchorCell.ForceSendFields, "SheetId")
	case req.DeleteBanding != nil:
		if !sel.All {
			return nil, invalid("sheet selector requires all for banding.clear")
		}

		if req.DeleteBanding.BandedRangeId != 0 {
			return nil, invalid("all conflicts with bandedRangeId")
		}
		out := []*api.Request{}

		for _, b := range sh.BandedRanges {
			if b != nil {
				out = append(out, &api.Request{DeleteBanding: &api.DeleteBandingRequest{BandedRangeId: b.BandedRangeId, ForceSendFields: []string{"BandedRangeId"}}})
			}
		}

		return out, nil
	case req.DeleteConditionalFormatRule != nil:
		if sel.All {
			for _, field := range req.DeleteConditionalFormatRule.ForceSendFields {
				if field == "Index" {
					return nil, invalid("all conflicts with explicit index")
				}
			}

			if req.DeleteConditionalFormatRule.Index != 0 {
				return nil, invalid("all conflicts with index")
			}

			out := []*api.Request{}
			for i := len(sh.ConditionalFormats) - 1; i >= 0; i-- {
				out = append(out, &api.Request{DeleteConditionalFormatRule: &api.DeleteConditionalFormatRuleRequest{SheetId: sid, Index: int64(i), ForceSendFields: []string{"SheetId", "Index"}}})
			}

			return out, nil
		}

		if req.DeleteConditionalFormatRule.Index < 0 || req.DeleteConditionalFormatRule.Index >= int64(len(sh.ConditionalFormats)) {
			return nil, invalid("conditional rule index is out of range")
		}

		if e := rejectConflictingSheetID(req.DeleteConditionalFormatRule.SheetId, req.DeleteConditionalFormatRule.ForceSendFields, "SheetId", sid); e != nil {
			return nil, e
		}
		req.DeleteConditionalFormatRule.SheetId = sid
		req.DeleteConditionalFormatRule.ForceSendFields = append(req.DeleteConditionalFormatRule.ForceSendFields, "SheetId", "Index")
	default:
		return nil, invalid("sheet selector is not supported by this operation")
	}

	return []*api.Request{req}, nil
}

func rejectConflictingSheetID(current int64, fields []string, field string, want int64) error {
	if current == want {
		return nil
	}
	explicit := current != 0

	for _, f := range fields {
		if f == field {
			explicit = true
		}
	}

	if explicit {
		return invalid("sheet selector conflicts with native sheet ID")
	}

	return nil
}
