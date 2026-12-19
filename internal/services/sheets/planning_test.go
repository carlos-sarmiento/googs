package sheets

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	api "google.golang.org/api/sheets/v4"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
)

func TestPlannedNativeMutationsComposeAtomically(t *testing.T) {
	var writes int
	var submitted api.BatchUpdateSpreadsheetRequest

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if r.Method == "GET" {
			w.Write([]byte(dropdownBook))
			return
		}

		writes++

		if r.Method != "POST" || r.URL.Path != "/v4/spreadsheets/book:batchUpdate" {
			t.Error(r.Method, r.URL.Path)
		}

		json.NewDecoder(r.Body).Decode(&submitted)
		w.Write([]byte(`{"spreadsheetId":"book"}`))
	}))
	defer srv.Close()
	s := Service{Accounts: &provider{client: srv.Client()}, Endpoint: srv.URL + "/"}

	r := registry.New()
	if e := s.Register(r); e != nil {
		t.Fatal(e)
	}
	cases := []struct{ name, extra, key string }{
		{"sheets_add_tab", `"request":{"properties":{"title":"Added","index":2}}`, "addSheet"},
		{"sheets_banding_set", `"range":"Tab!D2:E4","request":{"bandedRange":{"rowProperties":{"firstBandColorStyle":{"rgbColor":{"red":1}}},"columnProperties":{"secondBandColorStyle":{"rgbColor":{"blue":1}}}}}`, "addBanding"},
		{"sheets_chart_delete", `"request":{"objectId":3}`, "deleteEmbeddedObject"},
		{"sheets_chart_update", `"request":{"chartId":3,"spec":{"title":"Updated","basicChart":{"chartType":"LINE","legendPosition":"BOTTOM_LEGEND"}}}`, "updateChartSpec"},
		{"sheets_filter_set", `"range":"Tab!D2:E4","request":{}`, "setBasicFilter"},
		{"sheets_format", `"range":"Tab!D2:E4","request":{"cell":{"userEnteredFormat":{"textFormat":{"bold":true}}},"fields":"userEnteredFormat.textFormat.bold"}`, "repeatCell"},
		{"sheets_merge", `"range":"Tab!D2:E4","request":{"mergeType":"MERGE_ALL"}`, "mergeCells"},
		{"sheets_named_ranges_add", `"range":"Tab!D2:E4","request":{"namedRange":{"name":"Named"}}`, "addNamedRange"},
		{"sheets_number_format", `"range":"Tab!D2:E4","request":{"cell":{"userEnteredFormat":{"numberFormat":{"type":"NUMBER","pattern":"0.00"}}},"fields":"userEnteredFormat.numberFormat"}`, "repeatCell"},
		{"sheets_unmerge", `"range":"Tab!D2:E4","request":{}`, "unmergeCells"},
		{"sheets_table_create", `"range":"Tab!D2:E4","request":{"table":{"name":"NewTable","columnProperties":[{"columnIndex":0,"columnName":"One","columnType":"TEXT"},{"columnIndex":1,"columnName":"Two","columnType":"DOUBLE"}]}}`, "addTable"},
	}
	var requests []*api.Request

	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			op, ok := r.Get(tc.name)
			if !ok {
				t.Fatal(tc.name)
			}
			raw := json.RawMessage(fmt.Sprintf(`{"account":"personal","request_id":"plan-%d","spreadsheet_id":"book","plan_only":true,%s}`, i, tc.extra))

			result, e := op.Invoke(context.Background(), core.Access{}, raw)
			if e != nil {
				t.Fatal(e)
			}

			plan := result.(*PlannedBatch)
			if plan.Applied || len(plan.Requests) != 1 || writes != 0 {
				t.Fatal(plan, writes)
			}
			b, _ := json.Marshal(plan.Requests[0])
			var native map[string]any
			json.Unmarshal(b, &native)

			if native[tc.key] == nil {
				t.Fatal(string(b))
			}

			requests = append(requests, plan.Requests...)
		})
	}

	if len(requests) != len(cases) {
		t.Fatal("missing plan requests")
	}

	out, e := s.BatchTool(context.Background(), core.Access{}, BatchInput{SpreadsheetID: "book", Requests: requests})
	if e != nil || !out.Applied || writes != 1 || len(submitted.Requests) != len(cases) {
		t.Fatal(out, e, writes, len(submitted.Requests))
	}

	if submitted.Requests[0].AddSheet.Properties.Title != "Added" || submitted.Requests[0].AddSheet.Properties.Index != 2 || submitted.Requests[3].UpdateChartSpec.Spec.Title != "Updated" || submitted.Requests[9].UnmergeCells.Range.SheetId != 2 {
		t.Fatal(submitted.Requests)
	}
}

func TestBatchRequestPlanDoesNotApply(t *testing.T) {
	s := Service{} // no account provider: a plan must not open a Google client

	out, e := s.BatchTool(context.Background(), core.Access{}, BatchInput{SpreadsheetID: "book", PlanOnly: true, RequestsJSON: `[{"deleteSheet":{"sheetId":2}},{"addSheet":{"properties":{"title":"Replacement"}}}]`})
	if e != nil || out.Applied || len(out.Requests) != 2 {
		t.Fatal(out, e)
	}
}

func TestNativeFormatPlanningDefaultsAreNarrow(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			t.Fatal("planning wrote Google")
		}

		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(dropdownBook))
	}))
	defer srv.Close()
	s := Service{Accounts: &provider{client: srv.Client()}, Endpoint: srv.URL + "/"}

	r := registry.New()
	if e := s.Register(r); e != nil {
		t.Fatal(e)
	}

	for _, tc := range []struct{ name, request string }{{"sheets_format", `{"cell":{"userEnteredFormat":{"textFormat":{"bold":true}}}}`}, {"sheets_number_format", `{}`}, {"sheets_merge", `{}`}, {"sheets_banding_set", `{}`}} {
		op, _ := r.Get(tc.name)
		raw := json.RawMessage(`{"account":"personal","request_id":"plan","spreadsheet_id":"book","range":"Tab!D2:E4","plan_only":true,"request":` + tc.request + `}`)

		out, e := op.Invoke(context.Background(), core.Access{}, raw)
		if e != nil {
			t.Fatal(tc.name, e)
		}
		request := out.(*PlannedBatch).Requests[0]

		switch tc.name {
		case "sheets_format":
			if request.RepeatCell.Fields != "userEnteredFormat.textFormat.bold" {
				t.Fatal(request)
			}
		case "sheets_number_format":
			if request.RepeatCell.Fields != "userEnteredFormat.numberFormat" || request.RepeatCell.Cell.UserEnteredFormat.NumberFormat.Type != "NUMBER" {
				t.Fatal(request)
			}
		case "sheets_merge":
			if request.MergeCells.MergeType != "MERGE_ALL" {
				t.Fatal(request)
			}
		case "sheets_banding_set":
			color := request.AddBanding.BandedRange.RowProperties.SecondBandColorStyle.RgbColor
			if color.Red != color.Green || color.Green != color.Blue {
				t.Fatal("default table colors must be neutral", color)
			}
		}
	}
}

func TestNativePlanPreservesExplicitZeroAndFalse(t *testing.T) {
	s := Service{}

	r := registry.New()
	if e := s.Register(r); e != nil {
		t.Fatal(e)
	}

	for _, tc := range []struct{ name, request, fragment string }{
		{"sheets_add_tab", `{"properties":{"title":"First","index":0}}`, `"index":0`},
		{"sheets_format", `{"range":{"sheetId":0},"cell":{"userEnteredFormat":{"textFormat":{"bold":false}}}}`, `"bold":false`},
	} {
		op, _ := r.Get(tc.name)
		raw := json.RawMessage(`{"account":"personal","request_id":"plan","spreadsheet_id":"book","plan_only":true,"request":` + tc.request + `}`)

		out, e := op.Invoke(context.Background(), core.Access{}, raw)
		if e != nil {
			t.Fatal(e)
		}

		b, e := json.Marshal(out.(*PlannedBatch).Requests)
		if e != nil || !strings.Contains(string(b), tc.fragment) {
			t.Fatal("explicit SDK value dropped", string(b), e)
		}
	}
}

func TestLiteralBatchPlanPreservesExplicitZeroAndFalse(t *testing.T) {
	s := Service{}

	out, e := s.BatchTool(context.Background(), core.Access{}, BatchInput{SpreadsheetID: "book", PlanOnly: true, RequestsJSON: `[{"addSheet":{"properties":{"title":"First","index":0}}},{"repeatCell":{"range":{"sheetId":0},"cell":{"userEnteredFormat":{"textFormat":{"bold":false}}},"fields":"userEnteredFormat.textFormat.bold"}}]`})
	if e != nil {
		t.Fatal(e)
	}

	b, e := json.Marshal(out.Requests)
	if e != nil || !strings.Contains(string(b), `"index":0`) || !strings.Contains(string(b), `"bold":false`) {
		t.Fatal("literal SDK values dropped", string(b), e)
	}
}
