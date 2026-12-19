// Package sheets implements native typed Google Sheets operations.
package sheets

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"google.golang.org/api/drive/v3"
	gapi "google.golang.org/api/googleapi"
	"google.golang.org/api/option"
	api "google.golang.org/api/sheets/v4"

	"github.com/carlos-sarmiento/googs/internal/accounts"
	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
	"github.com/carlos-sarmiento/googs/internal/transfers"
)

type Service struct {
	Accounts                accounts.Provider
	Transfers               *transfers.Store
	Endpoint, DriveEndpoint string
}

func (s *Service) client(ctx context.Context, a core.Account, write bool, extraScopes ...string) (*api.Service, error) {
	scope := api.SpreadsheetsReadonlyScope
	if write {
		scope = api.SpreadsheetsScope
	}

	h, e := s.Accounts.Client(a, append([]string{scope}, extraScopes...)...)
	if e != nil {
		return nil, wrapErr(e)
	}

	opts := []option.ClientOption{option.WithHTTPClient(h)}
	if s.Endpoint != "" {
		opts = append(opts, option.WithEndpoint(s.Endpoint))
	}

	return wrapResult(api.NewService(ctx, opts...))
}

func (s *Service) drive(ctx context.Context, a core.Account, write bool) (*drive.Service, error) {
	scope := drive.DriveReadonlyScope
	if write {
		scope = drive.DriveScope
	}

	h, e := s.Accounts.Client(a, scope)
	if e != nil {
		return nil, wrapErr(e)
	}

	opts := []option.ClientOption{option.WithHTTPClient(h)}
	if s.DriveEndpoint != "" {
		opts = append(opts, option.WithEndpoint(s.DriveEndpoint))
	}

	return wrapResult(drive.NewService(ctx, opts...))
}
func invalid(message string) error { return core.E("invalid_argument", 400, message) }
func required(values ...string) error {
	for _, v := range values {
		if strings.TrimSpace(v) == "" {
			return invalid("required value is empty")
		}
	}

	return nil
}

type GetInput struct {
	registry.AccountInput
	SpreadsheetID  string `json:"spreadsheet_id"`
	Range          string `json:"range"`
	Render         string `json:"render,omitempty"`
	Dimension      string `json:"dimension,omitempty"`
	DateTimeRender string `json:"date_time_render,omitempty"`
}

func (in GetInput) Validate() error {
	if e := required(in.SpreadsheetID, in.Range); e != nil {
		return e
	}

	if in.Render != "" && in.Render != "FORMATTED_VALUE" && in.Render != "UNFORMATTED_VALUE" && in.Render != "FORMULA" {
		return invalid("invalid render option")
	}

	if in.Dimension != "" && in.Dimension != "ROWS" && in.Dimension != "COLUMNS" {
		return invalid("invalid major dimension")
	}

	if in.DateTimeRender != "" && in.DateTimeRender != "SERIAL_NUMBER" && in.DateTimeRender != "FORMATTED_STRING" {
		return invalid("invalid date/time render option")
	}

	return nil
}

type MetadataInput struct {
	registry.AccountInput
	SpreadsheetID   string   `json:"spreadsheet_id"`
	IncludeGridData bool     `json:"include_grid_data,omitempty"`
	Ranges          []string `json:"ranges,omitempty"`
	Fields          string   `json:"fields,omitempty"`
}

func (in MetadataInput) Validate() error { return required(in.SpreadsheetID) }

type UpdateInput struct {
	registry.MutationInput
	SpreadsheetID           string  `json:"spreadsheet_id"`
	Range                   string  `json:"range"`
	Values                  [][]any `json:"values,omitempty"`
	ValuesJSON              string  `json:"values_json,omitempty"`
	UploadID                string  `json:"upload_id,omitempty"`
	UploadFormat            string  `json:"upload_format,omitempty"`
	Input                   string  `json:"input,omitempty"`
	Dimension               string  `json:"dimension,omitempty"`
	IncludeValuesInResponse bool    `json:"include_values_in_response,omitempty"`
	Insert                  string  `json:"insert,omitempty"`
	CopyValidationFrom      string  `json:"copy_validation_from,omitempty"`
	FailOnFormulaError      bool    `json:"fail_on_formula_error,omitempty"`
}

func (in UpdateInput) values() ([][]any, error) {
	if in.UploadID != "" {
		if in.Values != nil || in.ValuesJSON != "" {
			return nil, invalid("upload_id, values and values_json are mutually exclusive")
		}

		return nil, nil
	}

	if in.Values != nil && in.ValuesJSON != "" {
		return nil, invalid("values and values_json are mutually exclusive")
	}

	v := in.Values
	if in.ValuesJSON != "" {
		if e := registry.DecodeProviderJSON([]byte(in.ValuesJSON), &v); e != nil {
			return nil, invalid("values_json must be a literal JSON array of rows")
		}
	}

	if len(v) == 0 {
		return nil, invalid("at least one values row is required")
	}

	for _, row := range v {
		for _, value := range row {
			switch value.(type) {
			case nil, string, bool, float64, json.Number:
			default:
				return nil, invalid("cells must be strings, numbers, booleans, or null")
			}
		}
	}

	return v, nil
}

func (in UpdateInput) Validate() error {
	if in.UploadFormat != "" && in.UploadID == "" {
		return invalid("upload_format requires upload_id")
	}

	if in.UploadFormat != "" && in.UploadFormat != "json" && in.UploadFormat != "csv" && in.UploadFormat != "tsv" {
		return invalid("upload_format must be json, csv or tsv")
	}

	if e := required(in.SpreadsheetID, in.Range); e != nil {
		return e
	}

	if in.Input != "" && in.Input != "RAW" && in.Input != "USER_ENTERED" {
		return invalid("input must be RAW or USER_ENTERED")
	}

	if in.Dimension != "" && in.Dimension != "ROWS" && in.Dimension != "COLUMNS" {
		return invalid("invalid major dimension")
	}

	if in.Insert != "" && in.Insert != "OVERWRITE" && in.Insert != "INSERT_ROWS" {
		return invalid("invalid insert mode")
	}
	_, e := in.values()

	return e
}

type ClearInput struct {
	registry.MutationInput
	SpreadsheetID string `json:"spreadsheet_id"`
	Range         string `json:"range"`
}

func (in ClearInput) Validate() error { return required(in.SpreadsheetID, in.Range) }

type BatchValuesInput struct {
	registry.MutationInput
	SpreadsheetID           string            `json:"spreadsheet_id"`
	Data                    []*api.ValueRange `json:"data,omitempty"`
	DataJSON                string            `json:"data_json,omitempty"`
	UploadID                string            `json:"upload_id,omitempty"`
	Input                   string            `json:"input,omitempty"`
	IncludeValuesInResponse bool              `json:"include_values_in_response,omitempty"`
	ResponseRender          string            `json:"response_render,omitempty"`
	ResponseDateTimeRender  string            `json:"response_date_time_render,omitempty"`
}

func (in BatchValuesInput) Validate() error {
	if in.UploadID != "" {
		if in.Data != nil || in.DataJSON != "" {
			return invalid("upload_id, data and data_json are mutually exclusive")
		}

		return required(in.SpreadsheetID)
	}

	if in.DataJSON != "" {
		if in.Data != nil {
			return invalid("data and data_json are mutually exclusive")
		}

		if e := registry.DecodeProviderJSON([]byte(in.DataJSON), &in.Data); e != nil {
			return invalid("data_json must be a literal array of value ranges")
		}
	}

	if e := required(in.SpreadsheetID); e != nil {
		return e
	}

	if len(in.Data) == 0 {
		return invalid("data is required")
	}

	for _, v := range in.Data {
		if v == nil {
			return invalid("null value range")
		}

		if e := (UpdateInput{SpreadsheetID: in.SpreadsheetID, Range: v.Range, Values: v.Values, Dimension: v.MajorDimension, Input: in.Input}).Validate(); e != nil {
			return e
		}
	}

	return (GetInput{SpreadsheetID: in.SpreadsheetID, Range: "validation", Render: in.ResponseRender, DateTimeRender: in.ResponseDateTimeRender}).Validate()
}

type BatchInput struct {
	registry.MutationInput
	PlanOnly                     bool           `json:"plan_only,omitempty"`
	SpreadsheetID                string         `json:"spreadsheet_id"`
	Requests                     []*api.Request `json:"requests,omitempty"`
	RequestsJSON                 string         `json:"requests_json,omitempty"`
	UploadID                     string         `json:"upload_id,omitempty"`
	IncludeSpreadsheetInResponse bool           `json:"include_spreadsheet_in_response,omitempty"`
}

func (in BatchInput) Validate() error {
	if in.UploadID != "" {
		if in.Requests != nil || in.RequestsJSON != "" {
			return invalid("upload_id, requests and requests_json are mutually exclusive")
		}

		return required(in.SpreadsheetID)
	}

	if in.RequestsJSON != "" {
		if in.Requests != nil {
			return invalid("requests and requests_json are mutually exclusive")
		}

		if e := registry.DecodeProviderJSON([]byte(in.RequestsJSON), &in.Requests); e != nil {
			return invalid("requests_json must be a literal array of requests")
		}
	}

	if e := required(in.SpreadsheetID); e != nil {
		return e
	}

	if len(in.Requests) == 0 || len(in.Requests) > 1000 {
		return invalid("requests must contain 1 through 1000 entries")
	}

	for _, r := range in.Requests {
		if r == nil {
			return invalid("null batch request")
		}

		b, e := json.Marshal(r)
		if e != nil {
			return wrapErr(e)
		}

		var fields map[string]json.RawMessage
		if json.Unmarshal(b, &fields) != nil || len(fields) != 1 {
			return invalid("each batch request must specify exactly one operation")
		}
	}

	return nil
}

type CreateInput struct {
	registry.MutationInput
	Title  string   `json:"title"`
	Sheets []string `json:"sheets,omitempty"`
	Parent string   `json:"parent,omitempty"`
}

func (in CreateInput) Validate() error {
	if e := required(in.Title); e != nil {
		return e
	}
	seen := map[string]bool{}

	for _, name := range in.Sheets {
		if e := required(name); e != nil {
			return e
		}

		if seen[name] {
			return invalid("duplicate sheet title")
		}
		seen[name] = true
	}

	return nil
}

type CopyInput struct {
	registry.MutationInput
	SpreadsheetID string `json:"spreadsheet_id"`
	Title         string `json:"title"`
	Parent        string `json:"parent,omitempty"`
}

func (in CopyInput) Validate() error { return required(in.SpreadsheetID, in.Title) }

type ExportInput struct {
	registry.AccountInput
	SpreadsheetID string `json:"spreadsheet_id"`
	Format        string `json:"format,omitempty"`
}

func (in ExportInput) Validate() error {
	if e := required(in.SpreadsheetID); e != nil {
		return e
	}

	if in.Format != "" && exportTypes[in.Format] == "" {
		return invalid("format must be xlsx, ods, pdf, csv, or tsv")
	}

	return nil
}

var exportTypes = map[string]string{"xlsx": "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", "ods": "application/vnd.oasis.opendocument.spreadsheet", "pdf": "application/pdf", "csv": "text/csv", "tsv": "text/tab-separated-values"}

func (s *Service) Get(ctx context.Context, a core.Access, in GetInput) (*api.ValueRange, error) {
	if e := in.Validate(); e != nil {
		return nil, e
	}

	c, e := s.client(ctx, a.Account, false)
	if e != nil {
		return nil, e
	}

	q := c.Spreadsheets.Values.Get(in.SpreadsheetID, in.Range).Context(ctx)
	if in.Render != "" {
		q = q.ValueRenderOption(in.Render)
	}

	if in.Dimension != "" {
		q = q.MajorDimension(in.Dimension)
	}

	if in.DateTimeRender != "" {
		q = q.DateTimeRenderOption(in.DateTimeRender)
	}

	return wrapResult(q.Do())
}

func (s *Service) Metadata(ctx context.Context, a core.Access, in MetadataInput) (*api.Spreadsheet, error) {
	c, e := s.client(ctx, a.Account, false)
	if e != nil {
		return nil, e
	}

	q := c.Spreadsheets.Get(in.SpreadsheetID).IncludeGridData(in.IncludeGridData).Context(ctx)
	if in.Fields != "" {
		q = q.Fields(gapi.Field(in.Fields))
	}

	if len(in.Ranges) > 0 {
		q = q.Ranges(in.Ranges...)
	}

	return wrapResult(q.Do())
}

func (s *Service) Update(ctx context.Context, a core.Access, in UpdateInput) (out *api.UpdateValuesResponse, err error) {
	if e := in.Validate(); e != nil {
		return nil, core.BeforeEffect(e)
	}

	if in.Insert != "" {
		return nil, core.BeforeEffect(invalid("insert is only valid for append"))
	}
	started := false

	if in.UploadID != "" {
		id := in.UploadID

		text, e := s.readInput(ctx, a, id, "sheets.update")
		if e != nil {
			return nil, core.BeforeEffect(e)
		}
		defer func() {
			if finishErr := s.Transfers.FinishUpload(ctx, id, a, err == nil, !started); finishErr != nil && err == nil {
				err = finishErr
			}
		}()

		in.UploadID = ""
		if in.UploadFormat == "csv" || in.UploadFormat == "tsv" {
			in.Values, e = parseTextValues(text, in.UploadFormat)
			if e != nil {
				return nil, core.BeforeEffect(e)
			}
		} else {
			in.ValuesJSON = text
		}
		in.UploadFormat = ""
	}

	if e := in.Validate(); e != nil {
		return nil, core.BeforeEffect(e)
	}

	v, _ := in.values()

	c, e := s.client(ctx, a.Account, true)
	if e != nil {
		return nil, core.BeforeEffect(e)
	}

	book, source, e := validationSource(ctx, c, in.SpreadsheetID, in.CopyValidationFrom)
	if e != nil {
		return nil, core.BeforeEffect(e)
	}

	input := in.Input
	if input == "" {
		input = "USER_ENTERED"
	}
	started = true

	out, err = c.Spreadsheets.Values.Update(in.SpreadsheetID, in.Range, &api.ValueRange{Values: v, MajorDimension: in.Dimension}).ValueInputOption(input).IncludeValuesInResponse(in.IncludeValuesInResponse).Context(ctx).Do()
	if err != nil {
		// Values.Update is the first provider write in this workflow. Its 400
		// response rejects the range/values before updating any cells. Do not
		// apply this classification to failures from postWrite below.
		var rejected *gapi.Error
		if errors.As(err, &rejected) && rejected.Code == http.StatusBadRequest {
			started = false
			return nil, core.BeforeEffect(invalid("values update rejected; check that the range, sheet and values are valid"))
		}

		return out, wrapErr(err)
	}
	err = postWrite(ctx, c, in.SpreadsheetID, out.UpdatedRange, book, source, in.FailOnFormulaError)

	return out, err
}

func (s *Service) Append(ctx context.Context, a core.Access, in UpdateInput) (out *api.AppendValuesResponse, err error) {
	if e := in.Validate(); e != nil {
		return nil, core.BeforeEffect(e)
	}
	started := false

	if in.UploadID != "" {
		id := in.UploadID

		text, e := s.readInput(ctx, a, id, "sheets.append")
		if e != nil {
			return nil, core.BeforeEffect(e)
		}
		defer func() {
			if finishErr := s.Transfers.FinishUpload(ctx, id, a, err == nil, !started); finishErr != nil && err == nil {
				err = finishErr
			}
		}()

		in.UploadID = ""
		if in.UploadFormat == "csv" || in.UploadFormat == "tsv" {
			in.Values, e = parseTextValues(text, in.UploadFormat)
			if e != nil {
				return nil, core.BeforeEffect(e)
			}
		} else {
			in.ValuesJSON = text
		}
		in.UploadFormat = ""
	}

	if e := in.Validate(); e != nil {
		return nil, core.BeforeEffect(e)
	}

	v, _ := in.values()

	c, e := s.client(ctx, a.Account, true)
	if e != nil {
		return nil, core.BeforeEffect(e)
	}

	book, source, e := validationSource(ctx, c, in.SpreadsheetID, in.CopyValidationFrom)
	if e != nil {
		return nil, core.BeforeEffect(e)
	}

	input := in.Input
	if input == "" {
		input = "USER_ENTERED"
	}

	q := c.Spreadsheets.Values.Append(in.SpreadsheetID, in.Range, &api.ValueRange{Values: v, MajorDimension: in.Dimension}).ValueInputOption(input).IncludeValuesInResponse(in.IncludeValuesInResponse).Context(ctx)
	if in.Insert != "" {
		q = q.InsertDataOption(in.Insert)
	}
	started = true

	out, err = q.Do()
	if err != nil {
		return out, wrapErr(err)
	}

	rng := ""
	if out.Updates != nil {
		rng = out.Updates.UpdatedRange
	}
	err = postWrite(ctx, c, in.SpreadsheetID, rng, book, source, in.FailOnFormulaError)

	return out, err
}

func (s *Service) Clear(ctx context.Context, a core.Access, in ClearInput) (*api.ClearValuesResponse, error) {
	c, e := s.client(ctx, a.Account, true)
	if e != nil {
		return nil, core.BeforeEffect(e)
	}

	return wrapResult(c.Spreadsheets.Values.Clear(in.SpreadsheetID, in.Range, &api.ClearValuesRequest{}).Context(ctx).Do())
}

func (s *Service) BatchValues(ctx context.Context, a core.Access, in BatchValuesInput) (out *api.BatchUpdateValuesResponse, err error) {
	if e := in.Validate(); e != nil {
		return nil, core.BeforeEffect(e)
	}
	started := false

	if in.UploadID != "" {
		id := in.UploadID

		text, e := s.readInput(ctx, a, id, "sheets.batch-update")
		if e != nil {
			return nil, core.BeforeEffect(e)
		}
		defer func() {
			if e := s.Transfers.FinishUpload(ctx, id, a, err == nil, !started); e != nil && err == nil {
				err = e
			}
		}()
		in.UploadID = ""
		in.DataJSON = text
	}

	if e := in.Validate(); e != nil {
		return nil, core.BeforeEffect(e)
	}

	if in.DataJSON != "" {
		_ = registry.DecodeProviderJSON([]byte(in.DataJSON), &in.Data)
		in.DataJSON = ""
	}

	c, e := s.client(ctx, a.Account, true)
	if e != nil {
		return nil, core.BeforeEffect(e)
	}

	input := in.Input
	if input == "" {
		input = "USER_ENTERED"
	}
	started = true

	return wrapResult(c.Spreadsheets.Values.BatchUpdate(in.SpreadsheetID, &api.BatchUpdateValuesRequest{Data: in.Data, ValueInputOption: input, IncludeValuesInResponse: in.IncludeValuesInResponse, ResponseValueRenderOption: in.ResponseRender, ResponseDateTimeRenderOption: in.ResponseDateTimeRender}).Context(ctx).Do())
}

func (s *Service) Batch(ctx context.Context, a core.Access, in BatchInput) (out *api.BatchUpdateSpreadsheetResponse, err error) {
	if in.PlanOnly {
		return nil, core.BeforeEffect(invalid("use the batch planning handler for plan_only requests"))
	}

	if e := in.Validate(); e != nil {
		return nil, core.BeforeEffect(e)
	}
	started := false

	if in.UploadID != "" {
		id := in.UploadID

		text, e := s.readInput(ctx, a, id, "sheets.batch-request")
		if e != nil {
			return nil, core.BeforeEffect(e)
		}
		defer func() {
			if e := s.Transfers.FinishUpload(ctx, id, a, err == nil, !started); e != nil && err == nil {
				err = e
			}
		}()
		in.UploadID = ""
		in.RequestsJSON = text
	}

	if e := in.Validate(); e != nil {
		return nil, core.BeforeEffect(e)
	}

	if in.RequestsJSON != "" {
		_ = registry.DecodeProviderJSON([]byte(in.RequestsJSON), &in.Requests)
		in.RequestsJSON = ""
	}

	if e := in.Validate(); e != nil {
		return nil, e
	}

	c, e := s.client(ctx, a.Account, true)
	if e != nil {
		return nil, core.BeforeEffect(e)
	}
	started = true

	out, err = c.Spreadsheets.BatchUpdate(in.SpreadsheetID, &api.BatchUpdateSpreadsheetRequest{Requests: in.Requests, IncludeSpreadsheetInResponse: in.IncludeSpreadsheetInResponse}).Context(ctx).Do()
	if err != nil {
		return out, wrapErr(err)
	}

	return out, checkDataSourceReplies(in.Requests, out)
}

func (s *Service) Create(ctx context.Context, a core.Access, in CreateInput) (*api.Spreadsheet, error) {
	if e := in.Validate(); e != nil {
		return nil, core.BeforeEffect(e)
	}
	var d *drive.Service

	if in.Parent != "" {
		var e error

		d, e = s.drive(ctx, a.Account, true)
		if e != nil {
			return nil, core.BeforeEffect(e)
		}
	}

	c, e := s.client(ctx, a.Account, true)
	if e != nil {
		return nil, core.BeforeEffect(e)
	}

	body := &api.Spreadsheet{Properties: &api.SpreadsheetProperties{Title: in.Title}}
	for _, name := range in.Sheets {
		body.Sheets = append(body.Sheets, &api.Sheet{Properties: &api.SheetProperties{Title: name}})
	}

	book, e := c.Spreadsheets.Create(body).Context(ctx).Do()
	if e != nil {
		return nil, wrapErr(e)
	}

	if d != nil {
		meta, e := d.Files.Get(book.SpreadsheetId).SupportsAllDrives(true).Fields("parents").Context(ctx).Do()
		if e == nil {
			q := d.Files.Update(book.SpreadsheetId, &drive.File{}).AddParents(in.Parent).SupportsAllDrives(true).Context(ctx)
			if len(meta.Parents) > 0 {
				q = q.RemoveParents(strings.Join(meta.Parents, ","))
			}
			_, e = q.Do()
		}

		if e != nil {
			return book, core.E("partial_failure", 502, "spreadsheet created as "+book.SpreadsheetId+" but folder placement failed; do not repeat creation")
		}
	}

	return book, nil
}

func (s *Service) Copy(ctx context.Context, a core.Access, in CopyInput) (*drive.File, error) {
	c, e := s.drive(ctx, a.Account, true)
	if e != nil {
		return nil, core.BeforeEffect(e)
	}

	f := &drive.File{Name: in.Title}
	if in.Parent != "" {
		f.Parents = []string{in.Parent}
	}

	return wrapResult(c.Files.Copy(in.SpreadsheetID, f).SupportsAllDrives(true).Fields("id,name,mimeType,webViewLink").Context(ctx).Do())
}

func (s *Service) Export(ctx context.Context, a core.Access, in ExportInput) (transfers.Metadata, error) {
	if e := in.Validate(); e != nil {
		return transfers.Metadata{}, e
	}

	format := in.Format
	if format == "" {
		format = "xlsx"
	}

	c, e := s.drive(ctx, a.Account, false)
	if e != nil {
		return transfers.Metadata{}, e
	}

	return wrapResult(s.Transfers.PrepareDownloadBounded(ctx, a, "sheets.export", "sheets", "spreadsheet."+format, exportTypes[format], transfers.ExportMaxBytes, func(job context.Context) (io.ReadCloser, error) {
		resp, e := c.Files.Export(in.SpreadsheetID, exportTypes[format]).Context(job).Download()
		if e != nil {
			return nil, wrapErr(e)
		}

		return resp.Body, nil
	}))
}

func (s *Service) descriptor(id, name, effect, description string) registry.Descriptor {
	if name == "" {
		name = strings.NewReplacer(".", "_", "-", "_").Replace(id)
	}

	scope := api.SpreadsheetsReadonlyScope
	if effect != "read" {
		scope = api.SpreadsheetsScope
	}

	if id == "sheets.export" {
		scope = drive.DriveReadonlyScope
	}

	if id == "sheets.copy" {
		scope = drive.DriveScope
	}

	return registry.Descriptor{ID: id, Name: name, Product: "sheets", Effect: effect, Description: description, Sources: []string{id}, MutatesProvider: effect != "read", AcceptsUpload: id == "sheets.chart.create" || id == "sheets.update-note" || id == "sheets.links.set" || id == "sheets.table.append" || id == "sheets.update" || id == "sheets.append" || id == "sheets.batch-update" || id == "sheets.batch-request", Preflight: func(ctx context.Context, a core.Access) error {
		scopes := []string{scope}
		if strings.HasPrefix(id, "sheets.datasource.") {
			scopes = append(scopes, bigQueryReadonlyScope)
		}
		_, e := s.Accounts.Client(a.Account, scopes...)

		return wrapErr(e)
	}}
}

func (s *Service) Register(r *registry.Registry) error {
	adds := []func() error{
		func() error {
			return registry.Add(r, s.descriptor("sheets.get", "sheets_read_range", "read", "Read cell values with render and dimension controls."), s.Get)
		},
		func() error {
			return registry.Add(r, s.descriptor("sheets.metadata", "", "read", "Read spreadsheet properties, sheets, named ranges and metadata."), s.Metadata)
		},
		func() error {
			return registry.Add(r, s.descriptor("sheets.raw", "", "read", "Read lossless raw spreadsheet JSON with optional exact sheet selection and grid data."), s.Raw)
		},
		func() error {
			return registry.Add(r, s.descriptor("sheets.update", "sheets_update_range", "write", "Update a range using typed values or the existing literal values_json field."), s.Update)
		},
		func() error {
			return registry.Add(r, s.descriptor("sheets.append", "", "write", "Append rows or columns to the table found within a range."), s.Append)
		},
		func() error {
			return registry.Add(r, s.descriptor("sheets.clear", "", "destructive", "Clear values from a range while retaining formatting."), s.Clear)
		},
		func() error {
			return registry.Add(r, s.descriptor("sheets.batch-update", "", "write", "Update several value ranges in one native API request."), s.BatchValues)
		},
		func() error {
			return registry.Add(r, s.descriptor("sheets.batch-request", "", "destructive", "Execute collected native requests atomically, or set plan_only to validate and return a replayable plan without changing Google. Destructive grant required because requests can delete sheets or cells."), s.BatchTool)
		},
		func() error {
			return registry.Add(r, s.descriptor("sheets.create", "", "write", "Create a spreadsheet and optional named sheets."), s.Create)
		},
		func() error {
			return registry.Add(r, s.descriptor("sheets.copy", "", "write", "Copy a spreadsheet to an optional Drive folder."), s.Copy)
		},
		func() error {
			return registry.Add(r, s.descriptor("sheets.export", "", "read", "Export spreadsheet bytes through an owned HTTP transfer."), s.Export)
		},
	}
	for _, add := range adds {
		if e := add(); e != nil {
			return e
		}
	}

	return s.registerOperations(r)
}
