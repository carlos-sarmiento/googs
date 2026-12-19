package sheets

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"

	gapi "google.golang.org/api/googleapi"
	api "google.golang.org/api/sheets/v4"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
	"github.com/carlos-sarmiento/googs/internal/strictjson"
)

type RawInput struct {
	registry.AccountInput
	SpreadsheetID   string `json:"spreadsheet_id"`
	Sheet           string `json:"sheet,omitempty"`
	IncludeGridData bool   `json:"include_grid_data,omitempty"`
}

func (in RawInput) Validate() error { return required(in.SpreadsheetID) }

// Raw deliberately bypasses typed provider models so new fields and explicit
// false/zero/empty values survive unchanged in the structured result.
func (s *Service) Raw(ctx context.Context, a core.Access, in RawInput) (map[string]json.RawMessage, error) {
	if e := in.Validate(); e != nil {
		return nil, e
	}

	c, e := s.Accounts.Client(a.Account, api.SpreadsheetsReadonlyScope)
	if e != nil {
		return nil, wrapErr(e)
	}

	base := s.Endpoint
	if base == "" {
		base = "https://sheets.googleapis.com/v4/"
	}

	u, e := url.Parse(strings.TrimRight(base, "/") + "/spreadsheets/" + url.PathEscape(in.SpreadsheetID))
	if e != nil {
		return nil, wrapErr(e)
	}

	q := url.Values{"alt": {"json"}, "prettyPrint": {"false"}}
	if in.Sheet != "" {
		q.Set("ranges", "'"+strings.ReplaceAll(in.Sheet, "'", "''")+"'")
	}

	if in.IncludeGridData {
		q.Set("includeGridData", "true")
	}
	u.RawQuery = q.Encode()

	req, e := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if e != nil {
		return nil, wrapErr(e)
	}

	response, e := c.Do(req)
	if e != nil {
		return nil, wrapErr(e)
	}
	defer response.Body.Close()

	if e = gapi.CheckResponse(response); e != nil {
		return nil, wrapErr(e)
	}

	data, e := io.ReadAll(io.LimitReader(response.Body, (16<<20)+1))
	if e != nil {
		return nil, wrapErr(e)
	}

	if len(data) > 16<<20 {
		return nil, core.E("response_too_large", 413, "raw spreadsheet exceeds 16 MiB; select one sheet or omit grid data")
	}

	var out map[string]json.RawMessage
	if e = strictjson.Decode(data, &out); e != nil {
		return nil, core.E("provider_error", 502, "invalid raw spreadsheet JSON")
	}

	return out, nil
}
