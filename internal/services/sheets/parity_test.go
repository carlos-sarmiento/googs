package sheets

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/carlos-sarmiento/googs/internal/parity"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
)

func TestInspectionParitySelections(t *testing.T) {
	fixture := `{"spreadsheetId":"book","namedRanges":[{"name":"Chosen","namedRangeId":"named"}],"dataSources":[{"dataSourceId":"source"}],"dataSourceSchedules":[{"enabled":true}],"sheets":[{"properties":{"sheetId":2,"title":"Tab"},"charts":[{"chartId":3}],"tables":[{"tableId":"table","name":"Named Table"}],"bandedRanges":[{"bandedRangeId":4}],"conditionalFormats":[{"ranges":[{"sheetId":2}]}],"data":[{"startRow":1,"startColumn":2,"rowData":[{"values":[{"note":"note","hyperlink":"https://example.org","dataValidation":{"strict":true},"formattedValue":"value","effectiveFormat":{"numberFormat":{"type":"NUMBER"}},"userEnteredFormat":{"numberFormat":{"type":"TEXT"}},"dataSourceTable":{"dataSourceId":"source","columns":[{"reference":{"name":"column"}}]}}]}]}]}]}`
	var gotRange, fields string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotRange = r.URL.Query().Get("ranges")
		fields = r.URL.Query().Get("fields")

		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(fixture))
	}))
	defer srv.Close()
	s := Service{Accounts: &provider{client: srv.Client()}, Endpoint: srv.URL + "/"}

	for _, kind := range []string{"banding.list", "chart.get", "chart.list", "conditional-format.list", "datasource.describe", "datasource.list", "datasource.table.describe", "datasource.table.list", "named-ranges.get", "named-ranges.list", "notes", "links.get", "read-format", "validation.get", "table.get", "table.list"} {
		t.Run(kind, func(t *testing.T) {
			id := int64(3)
			in := InspectInput{SpreadsheetID: "book", Sheet: "Tab", Range: "Tab!C2", NameOrID: "Chosen", ChartID: &id, DataSourceID: "source", TableID: "table", Anchor: "Tab!C2"}

			out, e := s.inspect(context.Background(), core.Access{}, in, kind)
			if e != nil || len(out.Items) != 1 {
				t.Fatal(out, e)
			}

			if kind == "datasource.describe" || kind == "datasource.list" {
				if len(out.Sheets) != 1 || len(out.DataSourceSchedules) != 1 || !out.DataSourceSchedules[0].Enabled || !strings.Contains(fields, "dataSourceSchedules") {
					t.Fatal("source context lost", out, fields)
				}
			}

			if gotRange != "Tab!C2" {
				t.Fatal(gotRange)
			}

			if kind == "table.get" {
				in.TableID = "Named Table"
				if _, e = s.inspect(context.Background(), core.Access{}, in, kind); e != nil {
					t.Fatal("table name lookup failed", e)
				}
			}

			if kind == "read-format" {
				if !strings.Contains(fields, "userEnteredFormat,formattedValue") {
					t.Fatal(fields)
				}

				in.Effective = true
				if _, e = s.inspect(context.Background(), core.Access{}, in, kind); e != nil {
					t.Fatal(e)
				}

				if !strings.Contains(fields, "effectiveFormat,formattedValue") {
					t.Fatal(fields)
				}
			}

			if kind == "notes" || kind == "links.get" || kind == "validation.get" {
				cell := out.Items[0].(Cell)
				if cell.Anchor != "Tab!C2" || cell.Data.Note != "note" || cell.Data.Hyperlink != "https://example.org" || cell.Data.DataValidation == nil {
					t.Fatal(cell)
				}
			}
		})
	}

	if _, e := s.inspect(context.Background(), core.Access{}, InspectInput{SpreadsheetID: "book", NameOrID: "missing"}, "named-ranges.get"); e == nil {
		t.Fatal("missing name reported success")
	}
}

func TestRawPreservesUnknownAndZeroFields(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("ranges") != "'A1''s'" || r.URL.Query().Get("includeGridData") != "true" {
			t.Error(r.URL.String())
		}

		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"unknown":{"enabled":false,"zero":0,"empty":[]},"spreadsheetId":"book"}`))
	}))
	defer srv.Close()
	s := Service{Accounts: &provider{client: srv.Client()}, Endpoint: srv.URL + "/"}

	out, e := s.Raw(context.Background(), core.Access{}, RawInput{SpreadsheetID: "book", Sheet: "A1's", IncludeGridData: true})
	if e != nil || string(out["unknown"]) != `{"enabled":false,"zero":0,"empty":[]}` {
		t.Fatal(out, e)
	}
}

func TestSheetsPolicyClassification(t *testing.T) {
	r := registry.New()
	if e := (&Service{}).Register(r); e != nil {
		t.Fatal(e)
	}

	for _, d := range r.List() {
		t.Run(d.ID, func(t *testing.T) {
			if d.Product != "sheets" || d.Preflight == nil {
				t.Fatal(d.ID)
			}

			var schema struct {
				Properties map[string]json.RawMessage
				Required   []string
			}
			if e := json.Unmarshal(d.InputSchema, &schema); e != nil {
				t.Fatal(e)
			}

			if schema.Properties["account"] == nil {
				t.Fatal("account missing")
			}

			if d.Effect == "read" {
				if d.MutatesProvider {
					t.Fatal("read classified mutating")
				}
			} else {
				if !d.MutatesProvider || schema.Properties["request_id"] == nil {
					t.Fatal("mutation ledger contract missing")
				}
			}

			if d.ID == "sheets.clear" || d.ID == "sheets.table.clear" || d.ID == "sheets.batch-request" {
				if d.Effect != "destructive" {
					t.Fatal("destructive policy missing")
				}
			}
		})
	}
}

func TestClearAndCopyWorkflow(t *testing.T) {
	var calls int

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++

		w.Header().Set("Content-Type", "application/json")

		if strings.Contains(r.URL.Path, ":clear") {
			if r.Method != "POST" || !strings.Contains(r.URL.Path, "Tab!A2") {
				t.Error(r.Method, r.URL.Path)
			}

			w.Write([]byte(`{"clearedRange":"Tab!A2"}`))

			return
		}
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)

		if body["name"] != "Copy" || body["parents"].([]any)[0] != "folder" || r.URL.Query().Get("supportsAllDrives") != "true" {
			t.Error(body, r.URL.String())
		}

		w.Write([]byte(`{"id":"copy"}`))
	}))
	defer srv.Close()

	s := Service{Accounts: &provider{client: srv.Client()}, Endpoint: srv.URL + "/", DriveEndpoint: srv.URL + "/"}
	if out, e := s.Clear(context.Background(), core.Access{}, ClearInput{SpreadsheetID: "book", Range: "Tab!A2"}); e != nil || out.ClearedRange != "Tab!A2" {
		t.Fatal(out, e)
	}

	if out, e := s.Copy(context.Background(), core.Access{}, CopyInput{SpreadsheetID: "book", Title: "Copy", Parent: "folder"}); e != nil || out.Id != "copy" {
		t.Fatal(out, e)
	}

	if calls != 2 {
		t.Fatal(calls)
	}
}

func TestReadValuesAndMetadataOptions(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if strings.Contains(r.URL.Path, "/values/") {
			if r.URL.Query().Get("valueRenderOption") != "FORMULA" || r.URL.Query().Get("majorDimension") != "COLUMNS" {
				t.Error(r.URL.String())
			}

			w.Write([]byte(`{"range":"Tab!A1","majorDimension":"COLUMNS","values":[["=1+1"]]}`))

			return
		}

		w.Write([]byte(`{"spreadsheetId":"book","properties":{"title":"Book"},"sheets":[{"properties":{"title":"Tab"}}]}`))
	}))
	defer srv.Close()
	s := Service{Accounts: &provider{client: srv.Client()}, Endpoint: srv.URL + "/"}

	out, e := s.Get(context.Background(), core.Access{}, GetInput{SpreadsheetID: "book", Range: "Tab!A1", Render: "FORMULA", Dimension: "COLUMNS"})
	if e != nil || out.Values[0][0] != "=1+1" {
		t.Fatal(out, e)
	}

	book, e := s.Metadata(context.Background(), core.Access{}, MetadataInput{SpreadsheetID: "book"})
	if e != nil || book.Properties.Title != "Book" || book.Sheets[0].Properties.Title != "Tab" {
		t.Fatal(book, e)
	}
}

func TestCreateNamedSheetsAndParentSuccess(t *testing.T) {
	var count int

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count++

		w.Header().Set("Content-Type", "application/json")

		switch r.Method {
		case "POST":
			var body struct {
				Properties struct{ Title string }
				Sheets     []struct{ Properties struct{ Title string } }
			}
			json.NewDecoder(r.Body).Decode(&body)

			if body.Properties.Title != "Book" || len(body.Sheets) != 2 || body.Sheets[1].Properties.Title != "Two" {
				t.Error(body)
			}

			w.Write([]byte(`{"spreadsheetId":"created"}`))
		case "GET":
			w.Write([]byte(`{"parents":["root"]}`))
		case "PATCH":
			if r.URL.Query().Get("addParents") != "folder" || r.URL.Query().Get("removeParents") != "root" {
				t.Error(r.URL.String())
			}

			w.Write([]byte(`{"id":"created"}`))
		default:
			t.Error(r.Method)
		}
	}))
	defer srv.Close()
	s := Service{Accounts: &provider{client: srv.Client()}, Endpoint: srv.URL + "/", DriveEndpoint: srv.URL + "/"}

	out, e := s.Create(context.Background(), core.Access{}, CreateInput{Title: "Book", Sheets: []string{"One", "Two"}, Parent: "folder"})
	if e != nil || out.SpreadsheetId != "created" || count != 3 {
		t.Fatal(out, e, count)
	}
}

func TestSheetsFieldReviewsMatchSchemas(t *testing.T) {
	inventoryBytes, e := os.ReadFile("../../../testdata/parity-evidence/operation-inventory.json")
	if e != nil {
		t.Fatal(e)
	}

	reviewBytes, e := os.ReadFile("../../../testdata/parity-evidence/sheets-parity-reviews.json")
	if e != nil {
		t.Fatal(e)
	}
	var inv parity.Inventory
	var reviews map[string]parity.Review

	if e = json.Unmarshal(inventoryBytes, &inv); e != nil {
		t.Fatal(e)
	}

	if e = json.Unmarshal(reviewBytes, &reviews); e != nil {
		t.Fatal(e)
	}

	r := registry.New()
	if e = (&Service{}).Register(r); e != nil {
		t.Fatal(e)
	}

	report, e := parity.Analyze(inv, r, reviews)
	if e != nil {
		t.Fatal(e)
	}

	for _, row := range report.Operations {
		if _, reviewed := reviews[row.ID]; reviewed && row.State != "qualified" {
			t.Error(row.ID, row.Gaps)
		}
	}

	if report.Qualified != len(reviews) {
		t.Fatal(report.Qualified, len(reviews))
	}
}
