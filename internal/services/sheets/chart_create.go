package sheets

import (
	"context"
	"encoding/json"

	api "google.golang.org/api/sheets/v4"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
	"github.com/carlos-sarmiento/googs/internal/sheetschart"
)

type ChartCreateInput struct {
	registry.MutationInput
	SpreadsheetID string             `json:"spreadsheet_id"`
	Chart         *api.EmbeddedChart `json:"chart,omitempty"`
	Spec          *api.ChartSpec     `json:"spec,omitempty"`
	SpecJSON      string             `json:"spec_json,omitempty"`
	UploadID      string             `json:"upload_id,omitempty"`
	Sheet         string             `json:"sheet,omitempty"`
	Anchor        string             `json:"anchor,omitempty"`
	Width         *int64             `json:"width,omitempty"`
	Height        *int64             `json:"height,omitempty"`
	PlanOnly      bool               `json:"plan_only,omitempty"`
}

func (in ChartCreateInput) Validate() error {
	if e := required(in.SpreadsheetID); e != nil {
		return e
	}

	n := 0
	if in.Chart != nil {
		n++
	}

	if in.Spec != nil {
		n++
	}

	if in.SpecJSON != "" {
		n++
	}

	if in.UploadID != "" {
		n++
	}

	if n != 1 {
		return invalid("choose chart, spec, spec_json or upload_id")
	}

	if in.Width != nil && *in.Width <= 0 || in.Height != nil && *in.Height <= 0 {
		return invalid("chart width and height must be positive")
	}

	if in.Anchor != "" {
		if _, e := sheetschart.ParseAnchor(in.Anchor); e != nil {
			return invalid(e.Error())
		}
	}

	return nil
}

func (s *Service) ChartCreate(ctx context.Context, a core.Access, in ChartCreateInput) (out *PlannedBatch, err error) {
	if e := in.Validate(); e != nil {
		return nil, core.BeforeEffect(e)
	}
	started := false

	if in.UploadID != "" {
		id := in.UploadID

		text, e := s.readInput(ctx, a, id, "sheets.chart.create")
		if e != nil {
			return nil, core.BeforeEffect(e)
		}
		defer func() {
			if e := s.Transfers.FinishUpload(ctx, id, a, err == nil && !in.PlanOnly, !started); e != nil && err == nil {
				err = e
			}
		}()
		in.UploadID = ""
		in.SpecJSON = text
	}

	chart := in.Chart
	if in.Spec != nil {
		chart = &api.EmbeddedChart{Spec: in.Spec}
	}

	if in.SpecJSON != "" {
		var object map[string]json.RawMessage
		if e := registry.DecodeProviderJSON([]byte(in.SpecJSON), &object); e != nil {
			return nil, core.BeforeEffect(invalid("invalid chart JSON"))
		}

		chart = &api.EmbeddedChart{}
		if _, ok := object["spec"]; ok {
			if e := registry.DecodeProviderJSON([]byte(in.SpecJSON), chart); e != nil {
				return nil, core.BeforeEffect(invalid("invalid embedded chart JSON"))
			}
		} else {
			chart.Spec = &api.ChartSpec{}
			if e := registry.DecodeProviderJSON([]byte(in.SpecJSON), chart.Spec); e != nil {
				return nil, core.BeforeEffect(invalid("invalid chart spec JSON"))
			}
		}
	}

	if chart == nil || chart.Spec == nil {
		return nil, core.BeforeEffect(invalid("chart spec is required"))
	}

	if in.Sheet != "" || in.Anchor != "" || sheetschart.HasZeroSheetIDs(chart.Spec) {
		c, e := s.client(ctx, a.Account, true)
		if e != nil {
			return nil, core.BeforeEffect(e)
		}

		book, e := c.Spreadsheets.Get(in.SpreadsheetID).Fields("sheets(properties)").Context(ctx).Do()
		if e != nil {
			return nil, core.BeforeEffect(e)
		}
		var sh *api.Sheet
		hasZero := false

		for _, candidate := range book.Sheets {
			if candidate == nil || candidate.Properties == nil {
				continue
			}

			if sh == nil {
				sh = candidate
			}

			if candidate.Properties.SheetId == 0 {
				hasZero = true
			}
		}

		if in.Sheet != "" {
			sh, e = findSheet(book, in.Sheet)
			if e != nil {
				return nil, core.BeforeEffect(e)
			}
		}

		if sh == nil {
			return nil, core.BeforeEffect(invalid("spreadsheet has no sheets"))
		}

		sheetschart.NormalizeZeroSheetIDs(chart.Spec, sh.Properties.SheetId, hasZero)

		if in.Sheet != "" || in.Anchor != "" {
			width, height := int64(600), int64(371)
			if in.Width != nil {
				width = *in.Width
			}

			if in.Height != nil {
				height = *in.Height
			}

			chart.Position, e = sheetschart.BuildPosition(sh.Properties.SheetId, in.Anchor, width, height)
			if e != nil {
				return nil, core.BeforeEffect(invalid(e.Error()))
			}
		}
	}
	started = !in.PlanOnly

	return s.finishRequests(ctx, a, in.SpreadsheetID, in.MutationInput, []*api.Request{{AddChart: &api.AddChartRequest{Chart: chart}}}, in.PlanOnly)
}
