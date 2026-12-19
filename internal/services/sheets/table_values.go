package sheets

import (
	"context"

	api "google.golang.org/api/sheets/v4"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
	"github.com/carlos-sarmiento/googs/internal/sheetsa1"
)

func findTable(book *api.Spreadsheet, id string) (*api.Table, *api.SheetProperties, error) {
	var table *api.Table
	var props *api.SheetProperties
	matches := 0

	for _, sh := range book.Sheets {
		if sh == nil || sh.Properties == nil {
			continue
		}

		for _, t := range sh.Tables {
			if t == nil {
				continue
			}

			if t.TableId == id {
				return t, sh.Properties, nil
			}

			if t.Name == id {
				table = t
				props = sh.Properties
				matches++
			}
		}
	}

	if matches > 1 {
		return nil, nil, invalid("ambiguous table name; use the ID")
	}

	if table == nil {
		return nil, nil, core.E("not_found", 404, "table not found")
	}

	return table, props, nil
}

type TableAppendInput struct {
	registry.MutationInput
	SpreadsheetID string  `json:"spreadsheet_id"`
	TableID       string  `json:"table_id"`
	Values        [][]any `json:"values,omitempty"`
	ValuesJSON    string  `json:"values_json,omitempty"`
	UploadID      string  `json:"upload_id,omitempty"`
	Input         string  `json:"input,omitempty"`
}

func (in TableAppendInput) Validate() error {
	if e := required(in.SpreadsheetID, in.TableID); e != nil {
		return e
	}

	return (UpdateInput{SpreadsheetID: in.SpreadsheetID, Range: "validation", Values: in.Values, ValuesJSON: in.ValuesJSON, UploadID: in.UploadID, Input: in.Input}).Validate()
}

func (s *Service) TableAppend(ctx context.Context, a core.Access, in TableAppendInput) (out *api.AppendValuesResponse, err error) {
	if e := in.Validate(); e != nil {
		return nil, core.BeforeEffect(e)
	}
	started := false

	if in.UploadID != "" {
		id := in.UploadID

		text, e := s.readInput(ctx, a, id, "sheets.table.append")
		if e != nil {
			return nil, core.BeforeEffect(e)
		}
		defer func() {
			if e := s.Transfers.FinishUpload(ctx, id, a, err == nil, !started); e != nil && err == nil {
				err = e
			}
		}()
		in.UploadID = ""
		in.ValuesJSON = text
	}

	if e := in.Validate(); e != nil {
		return nil, core.BeforeEffect(e)
	}
	values, _ := (UpdateInput{Values: in.Values, ValuesJSON: in.ValuesJSON}).values()

	c, e := s.client(ctx, a.Account, true)
	if e != nil {
		return nil, core.BeforeEffect(e)
	}

	book, e := c.Spreadsheets.Get(in.SpreadsheetID).Fields("sheets(properties,tables)").Context(ctx).Do()
	if e != nil {
		return nil, core.BeforeEffect(e)
	}

	table, props, e := findTable(book, in.TableID)
	if e != nil {
		return nil, core.BeforeEffect(e)
	}

	if table.Range == nil || table.Range.EndColumnIndex <= table.Range.StartColumnIndex || table.Range.EndRowIndex <= table.Range.StartRowIndex {
		return nil, core.BeforeEffect(invalid("table lacks a bounded range"))
	}

	width := table.Range.EndColumnIndex - table.Range.StartColumnIndex
	for _, row := range values {
		if int64(len(row)) > width {
			return nil, core.BeforeEffect(invalid("values exceed the table width"))
		}
	}

	mode := in.Input
	if mode == "" {
		mode = "USER_ENTERED"
	}
	started = true

	out, err = c.Spreadsheets.Values.Append(in.SpreadsheetID, sheetsa1.FormatGridRange(props.Title, table.Range), &api.ValueRange{Values: values}).ValueInputOption(mode).InsertDataOption("INSERT_ROWS").Context(ctx).Do()
	if err == nil && (out == nil || out.Updates == nil) {
		return out, core.E("partial_failure", 502, "table append was submitted but Google omitted update metadata; do not repeat the append")
	}

	return out, wrapErr(err)
}
