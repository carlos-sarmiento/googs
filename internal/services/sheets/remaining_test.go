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

func selectionBook() string {
	var book map[string]any
	json.Unmarshal([]byte(dropdownBook), &book)
	book["namedRanges"] = []any{map[string]any{"name": "Named", "namedRangeId": "named-id", "range": map[string]any{"sheetId": 2, "startRowIndex": 1, "endRowIndex": 4, "startColumnIndex": 3, "endColumnIndex": 5}}}
	sh := book["sheets"].([]any)[0].(map[string]any)
	sh["bandedRanges"] = []any{map[string]any{"bandedRangeId": 5}, map[string]any{"bandedRangeId": 6}}
	sh["conditionalFormats"] = []any{map[string]any{}, map[string]any{}, map[string]any{}}
	sh["tables"].([]any)[0].(map[string]any)["name"] = "NamedTable"
	b, _ := json.Marshal(book)

	return string(b)
}

func TestSheetAndNameSelectorsComposeExactProviderRequests(t *testing.T) {
	var writes int
	var submitted api.BatchUpdateSpreadsheetRequest

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if r.Method == "GET" {
			w.Write([]byte(selectionBook()))
			return
		}

		writes++

		json.NewDecoder(r.Body).Decode(&submitted)
		w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	s := Service{Accounts: &provider{client: srv.Client()}, Endpoint: srv.URL + "/"}

	reg := registry.New()
	if e := s.Register(reg); e != nil {
		t.Fatal(e)
	}
	cases := []struct {
		name, fields string
		count        int
	}{
		{"sheets_delete_tab", `"sheet":"Tab"`, 1},
		{"sheets_duplicate_tab", `"sheet":"Tab","request":{"newSheetName":"Copy","insertSheetIndex":0}`, 1},
		{"sheets_rename_tab", `"sheet":"Tab","request":{"properties":{"title":"Renamed"}}`, 1},
		{"sheets_reorder_tab", `"sheet":"Tab","request":{"properties":{"index":0}}`, 1},
		{"sheets_freeze", `"sheet":"Tab","request":{"properties":{"gridProperties":{"frozenRowCount":0,"frozenColumnCount":2}}}`, 1},
		{"sheets_find_replace", `"sheet":"Tab","request":{"find":"old","replacement":"","matchCase":true,"matchEntireCell":true,"searchByRegex":true,"includeFormulas":true}`, 1},
		{"sheets_named_ranges_delete", `"name_or_id":"Named"`, 1},
		{"sheets_named_ranges_update", `"name_or_id":"Named","range":"Tab!D2:E4","request":{"namedRange":{"name":"NewName"}}`, 1},
		{"sheets_banding_clear", `"sheet":"Tab","all":true`, 2},
		{"sheets_conditional_format_clear", `"sheet":"Tab","all":true`, 3},
		{"sheets_table_delete", `"name_or_id":"NamedTable","discard_data":true`, 1},
		{"sheets_conditional_format_add", `"range":"Tab!D2:E4","request":{"index":0,"rule":{"booleanRule":{"condition":{"type":"CUSTOM_FORMULA","values":[{"userEnteredValue":"=D2>0"}]},"format":{"textFormat":{"bold":false},"backgroundColorStyle":{"rgbColor":{"red":1,"green":1,"blue":1}}}}}}`, 1},
	}
	var all []*api.Request

	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			op, _ := reg.Get(tc.name)

			out, e := op.Invoke(context.Background(), core.Access{}, json.RawMessage(fmt.Sprintf(`{"account":"personal","request_id":"id%d","spreadsheet_id":"book","plan_only":true,%s}`, i, tc.fields)))
			if e != nil {
				t.Fatal(e)
			}

			plan := out.(*PlannedBatch)
			if plan.Applied || len(plan.Requests) != tc.count || writes != 0 {
				t.Fatal(plan, writes)
			}
			all = append(all, plan.Requests...)
		})
	}

	if _, e := s.BatchTool(context.Background(), core.Access{}, BatchInput{SpreadsheetID: "book", Requests: all}); e != nil {
		t.Fatal(e)
	}

	if writes != 1 || len(submitted.Requests) != 15 {
		t.Fatal(writes, len(submitted.Requests))
	}

	r := submitted.Requests
	if r[0].DeleteSheet.SheetId != 2 || r[1].DuplicateSheet.SourceSheetId != 2 || r[1].DuplicateSheet.NewSheetName != "Copy" || r[2].UpdateSheetProperties.Fields != "title" || r[3].UpdateSheetProperties.Fields != "index" {
		t.Fatal("tab selection mismatch")
	}

	if !strings.Contains(r[4].UpdateSheetProperties.Fields, "frozenRowCount") || r[4].UpdateSheetProperties.Properties.GridProperties.FrozenColumnCount != 2 {
		t.Fatal(r[4])
	}

	if r[5].FindReplace.SheetId != 2 || r[5].FindReplace.AllSheets || !r[5].FindReplace.IncludeFormulas || r[5].FindReplace.Replacement != "" {
		t.Fatal(r[5])
	}

	if r[6].DeleteNamedRange.NamedRangeId != "named-id" || r[7].UpdateNamedRange.NamedRange.NamedRangeId != "named-id" || r[7].UpdateNamedRange.Fields != "name,range" {
		t.Fatal(r[6], r[7])
	}

	if r[8].DeleteBanding.BandedRangeId != 5 || r[9].DeleteBanding.BandedRangeId != 6 || r[10].DeleteConditionalFormatRule.Index != 2 || r[11].DeleteConditionalFormatRule.Index != 1 || r[12].DeleteConditionalFormatRule.Index != 0 || r[13].DeleteTable.TableId != "table" {
		t.Fatal("clear ordering/table selector mismatch")
	}

	if r[14].AddConditionalFormatRule.Rule.Ranges[0].SheetId != 2 || r[14].AddConditionalFormatRule.Rule.BooleanRule.Condition.Values[0].UserEnteredValue != "=D2>0" {
		t.Fatal(r[14])
	}
}

func TestSheetSelectorsRejectWrongTargetsAndDestructiveMasks(t *testing.T) {
	var writes int

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			writes++
		}

		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(selectionBook()))
	}))
	defer srv.Close()
	s := Service{Accounts: &provider{client: srv.Client()}, Endpoint: srv.URL + "/"}
	reg := registry.New()
	s.Register(reg)

	cases := []struct{ name, fields string }{
		{"sheets_delete_tab", `"sheet":"missing"`},
		{"sheets_named_ranges_delete", `"name_or_id":"missing"`},
		{"sheets_freeze", `"sheet":"Tab","request":{"properties":{"gridProperties":{"rowCount":1}},"fields":"gridProperties.rowCount"}`},
		{"sheets_rename_tab", `"sheet":"Tab","request":{"properties":{"gridProperties":{"rowCount":1}},"fields":"gridProperties.rowCount"}`},
		{"sheets_table_delete", `"name_or_id":"NamedTable"`},
		{"sheets_conditional_format_clear", `"sheet":"Tab","all":true,"request":{"index":0}`},
		{"sheets_conditional_format_clear", `"sheet":"Tab","request":{"index":5}`},
		{"sheets_banding_clear", `"sheet":"Tab","all":true,"request":{"bandedRangeId":5}`},
	}
	for _, tc := range cases {
		op, _ := reg.Get(tc.name)
		if _, e := op.Invoke(context.Background(), core.Access{}, json.RawMessage(`{"account":"personal","request_id":"id","spreadsheet_id":"book",`+tc.fields+`}`)); e == nil {
			t.Error("invalid request accepted", tc)
		}
	}

	if writes != 0 {
		t.Fatal("invalid inputs mutated Google", writes)
	}
}

func TestSingleClearGradientAndUnscopedFindReplace(t *testing.T) {
	var requests []*api.Request

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if r.Method == "GET" {
			w.Write([]byte(selectionBook()))
			return
		}
		var b api.BatchUpdateSpreadsheetRequest
		json.NewDecoder(r.Body).Decode(&b)
		requests = append(requests, b.Requests...)

		w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	s := Service{Accounts: &provider{client: srv.Client()}, Endpoint: srv.URL + "/"}
	reg := registry.New()
	s.Register(reg)

	for _, tc := range []struct{ name, fields string }{
		{"sheets_banding_clear", `"request":{"bandedRangeId":6}`},
		{"sheets_conditional_format_clear", `"sheet":"Tab","request":{"index":0}`},
		{"sheets_conditional_format_add", `"range":"Tab!D2:E4","request":{"index":1,"rule":{"gradientRule":{"minpoint":{"type":"MIN","colorStyle":{"rgbColor":{"red":0,"green":0,"blue":0}}},"maxpoint":{"type":"MAX","colorStyle":{"rgbColor":{"red":1,"green":1,"blue":1}}}}}}`},
		{"sheets_find_replace", `"request":{"find":"x","replacement":"y","matchCase":false,"matchEntireCell":false,"searchByRegex":false,"includeFormulas":false}`},
	} {
		op, _ := reg.Get(tc.name)
		if _, e := op.Invoke(context.Background(), core.Access{}, json.RawMessage(`{"account":"personal","request_id":"id","spreadsheet_id":"book",`+tc.fields+`}`)); e != nil {
			t.Fatal(tc.name, e)
		}
	}

	if len(requests) != 4 || requests[0].DeleteBanding.BandedRangeId != 6 || requests[1].DeleteConditionalFormatRule.Index != 0 || requests[1].DeleteConditionalFormatRule.SheetId != 2 || requests[2].AddConditionalFormatRule.Rule.GradientRule.Minpoint.Type != "MIN" || !requests[3].FindReplace.AllSheets {
		t.Fatal(requests)
	}
}

func TestReorderFinalIndexAndFreezeDefaultFirstSheet(t *testing.T) {
	var writes int
	var last api.BatchUpdateSpreadsheetRequest

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if r.Method == "GET" {
			w.Write([]byte(`{"sheets":[{"properties":{"sheetId":7,"title":"First","index":0}},{"properties":{"sheetId":2,"title":"Tab","index":1}},{"properties":{"sheetId":3,"title":"Third","index":2}},{"properties":{"sheetId":4,"title":"Last","index":3}}]}`))
			return
		}

		writes++

		json.NewDecoder(r.Body).Decode(&last)
		w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	s := Service{Accounts: &provider{client: srv.Client()}, Endpoint: srv.URL + "/"}
	reg := registry.New()
	s.Register(reg)

	reorder, _ := reg.Get("sheets_reorder_tab")
	if _, e := reorder.Invoke(context.Background(), core.Access{}, json.RawMessage(`{"account":"personal","request_id":"id","spreadsheet_id":"book","sheet":"Tab","to":3}`)); e != nil {
		t.Fatal(e)
	}

	if last.Requests[0].UpdateSheetProperties.Properties.Index != 4 || last.Requests[0].UpdateSheetProperties.Properties.SheetId != 2 {
		t.Fatal(last)
	}

	freeze, _ := reg.Get("sheets_freeze")
	if _, e := freeze.Invoke(context.Background(), core.Access{}, json.RawMessage(`{"account":"personal","request_id":"id","spreadsheet_id":"book","request":{"properties":{"gridProperties":{"frozenRowCount":0}}}}`)); e != nil {
		t.Fatal(e)
	}

	if last.Requests[0].UpdateSheetProperties.Properties.SheetId != 7 || last.Requests[0].UpdateSheetProperties.Fields != "gridProperties.frozenRowCount" {
		t.Fatal(last)
	}

	if _, e := reorder.Invoke(context.Background(), core.Access{}, json.RawMessage(`{"account":"personal","request_id":"id","spreadsheet_id":"book","sheet":"Tab","to":4}`)); e == nil || writes != 2 {
		t.Fatal("invalid final index wrote", e, writes)
	}
}
