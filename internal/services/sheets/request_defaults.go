package sheets

import (
	"encoding/json"
	"strings"

	api "google.golang.org/api/sheets/v4"

	"github.com/carlos-sarmiento/googs/internal/sheetsformat"
)

func normalizeRequest(id string, r *api.Request) error {
	switch id {
	case "sheets.conditional-format.add":
		rule := r.AddConditionalFormatRule.Rule
		if rule == nil {
			return invalid("conditional rule is required")
		}

		if (rule.BooleanRule == nil) == (rule.GradientRule == nil) {
			return invalid("choose a Boolean or gradient rule")
		}

		if rule.GradientRule != nil && (rule.GradientRule.Minpoint == nil || rule.GradientRule.Maxpoint == nil) {
			return invalid("gradient rule requires minpoint and maxpoint")
		}

		if r.AddConditionalFormatRule.Index < 0 {
			return invalid("conditional rule index must be nonnegative")
		}

	case "sheets.rename-tab", "sheets.reorder-tab", "sheets.freeze":
		if e := normalizeSheetPropertiesRequest(id, r); e != nil {
			return e
		}
	case "sheets.named-ranges.update":
		if r.UpdateNamedRange.Fields == "" && r.UpdateNamedRange.NamedRange != nil {
			var fields []string
			if r.UpdateNamedRange.NamedRange.Name != "" {
				fields = append(fields, "name")
			}

			if r.UpdateNamedRange.NamedRange.Range != nil {
				fields = append(fields, "range")
			}
			r.UpdateNamedRange.Fields = strings.Join(fields, ",")
		}

	case "sheets.merge":
		if r.MergeCells.MergeType == "" {
			r.MergeCells.MergeType = "MERGE_ALL"
		}
	case "sheets.number-format":
		if r.RepeatCell.Cell == nil {
			r.RepeatCell.Cell = &api.CellData{}
		}

		if r.RepeatCell.Cell.UserEnteredFormat == nil {
			r.RepeatCell.Cell.UserEnteredFormat = &api.CellFormat{}
		}

		if r.RepeatCell.Cell.UserEnteredFormat.NumberFormat == nil {
			r.RepeatCell.Cell.UserEnteredFormat.NumberFormat = &api.NumberFormat{}
		}

		if r.RepeatCell.Cell.UserEnteredFormat.NumberFormat.Type == "" {
			r.RepeatCell.Cell.UserEnteredFormat.NumberFormat.Type = "NUMBER"
		}

		if r.RepeatCell.Fields == "" {
			r.RepeatCell.Fields = "userEnteredFormat.numberFormat"
		}

		if r.RepeatCell.Fields != "userEnteredFormat.numberFormat" {
			return invalid("number-format may only modify numberFormat")
		}
	case "sheets.format":
		if r.RepeatCell.Cell == nil || r.RepeatCell.Cell.UserEnteredFormat == nil {
			return invalid("format requires request.cell.userEnteredFormat")
		}

		if r.RepeatCell.Fields == "" {
			b, e := json.Marshal(r.RepeatCell.Cell.UserEnteredFormat)
			if e != nil {
				return wrapErr(e)
			}

			mask, _, e := sheetsformat.InferMask(b)
			if e != nil {
				return invalid(e.Error())
			}
			r.RepeatCell.Fields = mask
		} else {
			if sheetsformat.HasBordersTypo(r.RepeatCell.Fields) {
				return invalid("invalid format fields: use borders, not boarders")
			}
			r.RepeatCell.Fields, _ = sheetsformat.NormalizeMask(r.RepeatCell.Fields)
		}

		for _, field := range strings.Split(r.RepeatCell.Fields, ",") {
			if field != "userEnteredFormat" && !strings.HasPrefix(field, "userEnteredFormat.") {
				return invalid("format may only modify userEnteredFormat")
			}
		}
	case "sheets.banding.set":
		if r.AddBanding.BandedRange == nil {
			r.AddBanding.BandedRange = &api.BandedRange{}
		}

		b := r.AddBanding.BandedRange
		if b.RowProperties == nil && b.ColumnProperties == nil {
			b.RowProperties = &api.BandingProperties{HeaderColorStyle: &api.ColorStyle{RgbColor: &api.Color{Red: .9, Green: .9, Blue: .9}}, FirstBandColorStyle: &api.ColorStyle{RgbColor: &api.Color{Red: 1, Green: 1, Blue: 1}}, SecondBandColorStyle: &api.ColorStyle{RgbColor: &api.Color{Red: .96, Green: .96, Blue: .96}}}
		}
	}

	return nil
}

// normalizeSheetPropertiesRequest defaults and checks the field mask of the
// rename-tab, reorder-tab and freeze requests.
func normalizeSheetPropertiesRequest(id string, r *api.Request) error {
	p := r.UpdateSheetProperties
	if id == "sheets.freeze" && p.Properties != nil && p.Properties.GridProperties != nil && (p.Properties.GridProperties.FrozenRowCount < 0 || p.Properties.GridProperties.FrozenColumnCount < 0) {
		return invalid("frozen counts must be nonnegative")
	}

	if p.Properties == nil {
		p.Properties = &api.SheetProperties{}
	}
	allowed := map[string]bool{}

	switch id {
	case "sheets.conditional-format.add":
		rule := r.AddConditionalFormatRule.Rule
		if rule == nil {
			return invalid("conditional rule is required")
		}

		if (rule.BooleanRule == nil) == (rule.GradientRule == nil) {
			return invalid("choose a Boolean or gradient rule")
		}

		if rule.GradientRule != nil && (rule.GradientRule.Minpoint == nil || rule.GradientRule.Maxpoint == nil) {
			return invalid("gradient rule requires minpoint and maxpoint")
		}

		if r.AddConditionalFormatRule.Index < 0 {
			return invalid("conditional rule index must be nonnegative")
		}

	case "sheets.rename-tab":
		allowed["title"] = true

		if p.Fields == "" {
			p.Fields = "title"
		}
	case "sheets.reorder-tab":
		allowed["index"] = true

		if p.Fields == "" {
			p.Fields = "index"
		}
	case "sheets.freeze":
		allowed["gridProperties.frozenRowCount"] = true
		allowed["gridProperties.frozenColumnCount"] = true

		if p.Fields == "" {
			g := p.Properties.GridProperties
			if g != nil && (g.FrozenRowCount < 0 || g.FrozenColumnCount < 0) {
				return invalid("frozen counts must be nonnegative")
			}

			if g == nil {
				return invalid("freeze requires frozen row/column properties")
			}
			var fields []string

			for _, f := range g.ForceSendFields {
				if f == "FrozenRowCount" {
					fields = append(fields, "gridProperties.frozenRowCount")
				}

				if f == "FrozenColumnCount" {
					fields = append(fields, "gridProperties.frozenColumnCount")
				}
			}

			if g.FrozenRowCount != 0 {
				fields = append(fields, "gridProperties.frozenRowCount")
			}

			if g.FrozenColumnCount != 0 {
				fields = append(fields, "gridProperties.frozenColumnCount")
			}
			p.Fields = strings.Join(fields, ",")
		}
	}

	if p.Fields == "" {
		return invalid("explicit frozen count or fields mask is required")
	}

	for _, f := range strings.Split(p.Fields, ",") {
		if !allowed[strings.TrimSpace(f)] {
			return invalid("field mask exceeds the operation's sheet properties")
		}
	}

	return nil
}
