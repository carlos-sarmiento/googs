package sheets

import (
	"context"

	api "google.golang.org/api/sheets/v4"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
)

// PlannedBatch is the native replacement for appending CLI requests to a named
// batch file. A replayable plan makes no provider changes; clients concatenate
// its requests and submit one BatchTool call, preserving Google batch atomicity.
type PlannedBatch struct {
	SpreadsheetID string                              `json:"spreadsheet_id"`
	Applied       bool                                `json:"applied"`
	Requests      []*api.Request                      `json:"requests,omitempty"`
	Response      *api.BatchUpdateSpreadsheetResponse `json:"response,omitempty"`
}

func (s *Service) BatchTool(ctx context.Context, a core.Access, in BatchInput) (*PlannedBatch, error) {
	if e := in.Validate(); e != nil {
		return nil, core.BeforeEffect(e)
	}

	if !in.PlanOnly {
		result, e := s.Batch(ctx, a, in)
		if e != nil {
			return nil, e
		}

		return &PlannedBatch{SpreadsheetID: in.SpreadsheetID, Applied: true, Response: result}, nil
	}

	if in.UploadID != "" {
		id := in.UploadID

		text, e := s.readInput(ctx, a, id, "sheets.batch-request")
		if e != nil {
			return nil, core.BeforeEffect(e)
		}
		defer func() { _ = s.Transfers.FinishUpload(ctx, id, a, false, true) }()
		in.RequestsJSON = text
		in.UploadID = ""
	}

	if e := in.Validate(); e != nil {
		return nil, core.BeforeEffect(e)
	}

	if in.RequestsJSON != "" {
		_ = registry.DecodeProviderJSON([]byte(in.RequestsJSON), &in.Requests)
	}

	return &PlannedBatch{SpreadsheetID: in.SpreadsheetID, Applied: false, Requests: in.Requests}, nil
}
