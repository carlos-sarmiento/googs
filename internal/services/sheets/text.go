package sheets

import (
	"context"
	"strings"
	"unicode/utf16"

	api "google.golang.org/api/sheets/v4"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
	"github.com/carlos-sarmiento/googs/internal/sheetsa1"
)

type NoteInput struct {
	registry.MutationInput
	SpreadsheetID string  `json:"spreadsheet_id"`
	Range         string  `json:"range"`
	Note          *string `json:"note,omitempty"`
	UploadID      string  `json:"upload_id,omitempty"`
	PlanOnly      bool    `json:"plan_only,omitempty"`
}

func (in NoteInput) Validate() error {
	if e := required(in.SpreadsheetID, in.Range); e != nil {
		return e
	}

	if (in.Note == nil) == (in.UploadID == "") {
		return invalid("provide exactly one of note or upload_id")
	}

	return nil
}

func (s *Service) Note(ctx context.Context, a core.Access, in NoteInput) (out *PlannedBatch, err error) {
	if e := in.Validate(); e != nil {
		return nil, core.BeforeEffect(e)
	}
	started := false

	if in.UploadID != "" {
		id := in.UploadID

		text, e := s.readInput(ctx, a, id, "sheets.update-note")
		if e != nil {
			return nil, core.BeforeEffect(e)
		}
		defer func() {
			if e := s.Transfers.FinishUpload(ctx, id, a, err == nil && !in.PlanOnly, !started); e != nil && err == nil {
				err = e
			}
		}()
		in.Note = &text
	}

	c, e := s.client(ctx, a.Account, true)
	if e != nil {
		return nil, core.BeforeEffect(e)
	}

	_, rng, e := validationSource(ctx, c, in.SpreadsheetID, in.Range)
	if e != nil {
		return nil, core.BeforeEffect(e)
	}
	req := &api.Request{RepeatCell: &api.RepeatCellRequest{Range: rng, Cell: &api.CellData{Note: *in.Note, ForceSendFields: []string{"Note"}}, Fields: "note"}}
	started = !in.PlanOnly

	return s.finishRequests(ctx, a, in.SpreadsheetID, in.MutationInput, []*api.Request{req}, in.PlanOnly)
}

type LinkRun struct {
	Text string `json:"text"`
	URI  string `json:"uri,omitempty"`
}
type LinkCell struct {
	Cell string    `json:"cell"`
	URL  string    `json:"url,omitempty"`
	Text string    `json:"text,omitempty"`
	Runs []LinkRun `json:"runs,omitempty"`
}
type LinksInput struct {
	registry.MutationInput
	SpreadsheetID string     `json:"spreadsheet_id"`
	Cell          string     `json:"cell,omitempty"`
	URL           string     `json:"url,omitempty"`
	Text          string     `json:"text,omitempty"`
	Runs          []LinkRun  `json:"runs,omitempty"`
	RunsJSON      string     `json:"runs_json,omitempty"`
	Cells         []LinkCell `json:"cells,omitempty"`
	CellsJSON     string     `json:"cells_json,omitempty"`
	UploadID      string     `json:"upload_id,omitempty"`
	PlanOnly      bool       `json:"plan_only,omitempty"`
}

func (in LinksInput) specs() ([]LinkCell, error) {
	count := 0
	if in.Cells != nil {
		count++
	}

	if in.CellsJSON != "" {
		count++
	}

	if in.UploadID != "" {
		count++
	}

	single := in.Cell != "" || in.URL != "" || in.Text != "" || in.Runs != nil || in.RunsJSON != ""
	if count > 1 || count > 0 && single {
		return nil, invalid("choose cells, cells_json, upload_id, or the single-cell fields")
	}

	if in.UploadID != "" {
		return nil, nil
	}

	cells := in.Cells
	if in.CellsJSON != "" {
		if e := registry.DecodeProviderJSON([]byte(in.CellsJSON), &cells); e != nil {
			return nil, invalid("invalid cells_json")
		}
	}

	if count == 0 {
		runs := in.Runs
		if in.RunsJSON != "" {
			if runs != nil {
				return nil, invalid("runs and runs_json are mutually exclusive")
			}

			if e := registry.DecodeProviderJSON([]byte(in.RunsJSON), &runs); e != nil {
				return nil, invalid("invalid runs_json")
			}
		}
		cells = []LinkCell{{Cell: in.Cell, URL: in.URL, Text: in.Text, Runs: runs}}
	}

	if len(cells) == 0 || len(cells) > 1000 {
		return nil, invalid("links require 1 through 1000 cells")
	}

	for _, cell := range cells {
		r, e := sheetsa1.Parse(cell.Cell)
		if e != nil || r.StartRow < 1 || r.StartCol < 1 || r.StartRow != r.EndRow || r.StartCol != r.EndCol {
			return nil, invalid("each link target must be one cell")
		}

		if len(cell.Runs) > 0 {
			if cell.URL != "" || cell.Text != "" {
				return nil, invalid("runs conflict with url/text")
			}

			text := ""
			for _, run := range cell.Runs {
				text += run.Text
			}

			if text == "" {
				return nil, invalid("runs cannot produce empty text")
			}
		} else if strings.TrimSpace(cell.URL) == "" {
			return nil, invalid("link URL is required")
		}
	}

	return cells, nil
}

func (in LinksInput) Validate() error {
	if e := required(in.SpreadsheetID); e != nil {
		return e
	}
	_, e := in.specs()

	return e
}

func (s *Service) Links(ctx context.Context, a core.Access, in LinksInput) (out *PlannedBatch, err error) {
	if e := in.Validate(); e != nil {
		return nil, core.BeforeEffect(e)
	}
	started := false

	if in.UploadID != "" {
		id := in.UploadID

		text, e := s.readInput(ctx, a, id, "sheets.links.set")
		if e != nil {
			return nil, core.BeforeEffect(e)
		}
		defer func() {
			if e := s.Transfers.FinishUpload(ctx, id, a, err == nil && !in.PlanOnly, !started); e != nil && err == nil {
				err = e
			}
		}()
		in.UploadID = ""
		in.CellsJSON = text
	}

	cells, e := in.specs()
	if e != nil {
		return nil, core.BeforeEffect(e)
	}

	c, e := s.client(ctx, a.Account, true)
	if e != nil {
		return nil, core.BeforeEffect(e)
	}

	book, e := c.Spreadsheets.Get(in.SpreadsheetID).Fields("sheets(properties),namedRanges").Context(ctx).Do()
	if e != nil {
		return nil, core.BeforeEffect(e)
	}
	var requests []*api.Request

	for _, cell := range cells {
		rng, e := resolveRange(book, cell.Cell)
		if e != nil {
			return nil, core.BeforeEffect(e)
		}
		text := cell.Text
		var runs []*api.TextFormatRun

		if len(cell.Runs) > 0 {
			offset := 0

			for _, run := range cell.Runs {
				format := &api.TextFormat{}
				if strings.TrimSpace(run.URI) != "" {
					format.Link = &api.Link{Uri: run.URI}
				}

				runs = append(runs, &api.TextFormatRun{StartIndex: int64(offset), Format: format, ForceSendFields: []string{"StartIndex"}})
				text += run.Text
				offset += len(utf16.Encode([]rune(run.Text)))
			}
		} else {
			if text == "" {
				text = cell.URL
			}
			runs = []*api.TextFormatRun{{Format: &api.TextFormat{Link: &api.Link{Uri: cell.URL}}, ForceSendFields: []string{"StartIndex"}}}
		}
		value := &api.CellData{UserEnteredValue: &api.ExtendedValue{StringValue: &text}, TextFormatRuns: runs}
		requests = append(requests, &api.Request{UpdateCells: &api.UpdateCellsRequest{Range: rng, Rows: []*api.RowData{{Values: []*api.CellData{value}}}, Fields: "userEnteredValue,textFormatRuns,userEnteredFormat.textFormat.link"}})
	}
	started = !in.PlanOnly

	return s.finishRequests(ctx, a, in.SpreadsheetID, in.MutationInput, requests, in.PlanOnly)
}
