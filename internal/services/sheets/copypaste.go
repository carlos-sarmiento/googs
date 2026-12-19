package sheets

import (
	"context"
	"strings"

	api "google.golang.org/api/sheets/v4"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
)

type CopyPasteInput struct {
	registry.MutationInput
	SpreadsheetID string                `json:"spreadsheet_id"`
	Source        string                `json:"source,omitempty"`
	Dest          string                `json:"dest,omitempty"`
	Type          string                `json:"type,omitempty"`
	Transpose     bool                  `json:"transpose,omitempty"`
	Request       *api.CopyPasteRequest `json:"request,omitempty"`
}

func (in CopyPasteInput) Validate() error {
	if e := required(in.SpreadsheetID); e != nil {
		return e
	}

	if in.Request != nil {
		if in.Source != "" || in.Dest != "" || in.Type != "" || in.Transpose {
			return invalid("request and shorthand copy-paste fields are mutually exclusive")
		}

		if in.Request.Source == nil || in.Request.Destination == nil {
			return invalid("copy-paste request requires source and destination")
		}

		if in.Request.PasteOrientation != "" && in.Request.PasteOrientation != "NORMAL" && in.Request.PasteOrientation != "TRANSPOSE" {
			return invalid("invalid paste orientation")
		}
		_, e := pasteType(in.Request.PasteType)

		return e
	}

	if e := required(in.Source, in.Dest); e != nil {
		return e
	}
	_, e := pasteType(in.Type)

	return e
}

func pasteType(v string) (string, error) {
	v = strings.TrimPrefix(strings.ToUpper(strings.TrimSpace(v)), "PASTE_")
	if v == "" {
		v = "NORMAL"
	}

	switch v {
	case "NORMAL", "VALUES", "FORMAT", "NO_BORDERS", "FORMULA", "DATA_VALIDATION", "CONDITIONAL_FORMATTING":
		return "PASTE_" + v, nil
	}

	return "", invalid("invalid paste type")
}

func (s *Service) CopyPaste(ctx context.Context, a core.Access, in CopyPasteInput) (*api.BatchUpdateSpreadsheetResponse, error) {
	if e := in.Validate(); e != nil {
		return nil, core.BeforeEffect(e)
	}

	c, e := s.client(ctx, a.Account, true)
	if e != nil {
		return nil, core.BeforeEffect(e)
	}

	book, e := c.Spreadsheets.Get(in.SpreadsheetID).Fields("sheets(properties,tables),namedRanges").Context(ctx).Do()
	if e != nil {
		return nil, core.BeforeEffect(e)
	}

	req := in.Request
	if req == nil {
		req = &api.CopyPasteRequest{}

		req.Source, e = resolveRange(book, in.Source)
		if e != nil {
			return nil, core.BeforeEffect(e)
		}

		req.Destination, e = resolveRange(book, in.Dest)
		if e != nil {
			return nil, core.BeforeEffect(e)
		}
		req.PasteType, _ = pasteType(in.Type)

		req.PasteOrientation = "NORMAL"
		if in.Transpose {
			req.PasteOrientation = "TRANSPOSE"
		}
	} else {
		clone := *req
		req = &clone
		req.PasteType, _ = pasteType(req.PasteType)
	}
	req.Source = boundRange(book, req.Source)
	req.Destination = boundRange(book, req.Destination)

	requests := []*api.Request{{CopyPaste: req}}
	switch req.PasteType {
	case "PASTE_NORMAL", "PASTE_FORMAT", "PASTE_NO_BORDERS", "PASTE_DATA_VALIDATION":
		requests, e = validationCopyRequests(ctx, c, in.SpreadsheetID, book, req.Source, req.Destination, req.PasteOrientation == "TRANSPOSE")
		if e != nil {
			return nil, core.BeforeEffect(invalid(e.Error()))
		}
		requests[0].CopyPaste = req
	}

	return wrapResult(c.Spreadsheets.BatchUpdate(in.SpreadsheetID, &api.BatchUpdateSpreadsheetRequest{Requests: requests}).Context(ctx).Do())
}
