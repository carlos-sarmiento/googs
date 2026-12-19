package sheets

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	api "google.golang.org/api/sheets/v4"

	"github.com/carlos-sarmiento/googs/internal/core"
)

const dropdownBook = `{"sheets":[{"properties":{"sheetId":2,"title":"Tab","gridProperties":{"rowCount":20,"columnCount":10}},"tables":[{"tableId":"table","range":{"sheetId":2,"startRowIndex":0,"endRowIndex":4,"startColumnIndex":0,"endColumnIndex":2},"columnProperties":[{"columnIndex":0,"columnName":"Choice","columnType":"DROPDOWN","dataValidationRule":{"condition":{"type":"ONE_OF_LIST","values":[{"userEnteredValue":"old"}]}}},{"columnIndex":1,"columnName":"Keep","columnType":"TEXT"}]}]}]}`

func TestTableValidationSetClearAndPartialRejection(t *testing.T) {
	var writes []*api.BatchUpdateSpreadsheetRequest

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if r.Method == "GET" {
			w.Write([]byte(dropdownBook))
			return
		}
		var body api.BatchUpdateSpreadsheetRequest
		json.NewDecoder(r.Body).Decode(&body)
		writes = append(writes, &body)

		w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	s := Service{Accounts: &provider{client: srv.Client()}, Endpoint: srv.URL + "/"}
	ctx := context.Background()
	a := core.Access{}

	in := ValidationInput{SpreadsheetID: "book", Range: "Tab!A2:A4", Type: "ONE_OF_LIST", Values: []string{"yes", "no"}, FilteredRowsIncluded: true}
	if _, e := s.validationMutate(ctx, a, in, false); e != nil {
		t.Fatal(e)
	}

	if len(writes) != 1 || len(writes[0].Requests) != 1 || writes[0].Requests[0].UpdateTable == nil {
		t.Fatal(writes)
	}

	cols := writes[0].Requests[0].UpdateTable.Table.ColumnProperties
	if len(cols) != 2 || cols[0].DataValidationRule.Condition.Values[0].UserEnteredValue != "yes" || cols[1].ColumnName != "Keep" {
		t.Fatal(cols)
	}

	if _, e := s.validationMutate(ctx, a, ValidationInput{SpreadsheetID: "book", Range: "Tab!A2:A4", FilteredRowsIncluded: true}, true); e != nil {
		t.Fatal(e)
	}

	if len(writes) != 2 || writes[1].Requests[0].UpdateTable.Table.ColumnProperties[0].ColumnType != "TEXT" {
		t.Fatal(writes)
	}

	in.Range = "Tab!A2:A3"
	if _, e := s.validationMutate(ctx, a, in, false); e == nil {
		t.Fatal("partial table mutation accepted")
	}
	in.Range = "Tab!A2:A4"

	in.FilteredRowsIncluded = false
	if _, e := s.validationMutate(ctx, a, in, false); e == nil {
		t.Fatal("filtered rows contract ignored")
	}
	in.FilteredRowsIncluded = true

	in.Strict = true
	if _, e := s.validationMutate(ctx, a, in, false); e == nil {
		t.Fatal("unsupported table strictness ignored")
	}

	if len(writes) != 2 {
		t.Fatal("failed preflight mutated provider", len(writes))
	}
}

func TestCopyValidationFromTableProducesSupplementalRules(t *testing.T) {
	var batch api.BatchUpdateSpreadsheetRequest
	var updates int

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		switch r.Method {
		case "GET":
			w.Write([]byte(dropdownBook))
		case "PUT":
			updates++

			w.Write([]byte(`{"updatedRange":"Tab!D2:D4"}`))
		case "POST":
			json.NewDecoder(r.Body).Decode(&batch)
			w.Write([]byte(`{}`))
		default:
			t.Error(r.Method)
		}
	}))
	defer srv.Close()
	s := Service{Accounts: &provider{client: srv.Client()}, Endpoint: srv.URL + "/"}

	_, e := s.Update(context.Background(), core.Access{}, UpdateInput{SpreadsheetID: "book", Range: "Tab!D2:D4", Values: [][]any{{"old"}, {"old"}, {"old"}}, CopyValidationFrom: "Tab!A2:A4"})
	if e != nil {
		t.Fatal(e)
	}

	if updates != 1 || len(batch.Requests) < 2 || batch.Requests[0].CopyPaste == nil {
		t.Fatal(updates, batch.Requests)
	}
	found := false

	for _, req := range batch.Requests {
		if req.SetDataValidation != nil && req.SetDataValidation.Rule != nil {
			found = true

			if req.SetDataValidation.Range.StartColumnIndex != 3 || req.SetDataValidation.Rule.Condition.Values[0].UserEnteredValue != "old" {
				t.Fatal(req.SetDataValidation)
			}
		}
	}

	if !found {
		t.Fatal("table validation not reproduced")
	}
}

func TestOrdinaryValidationCannotOverwriteTableDropdown(t *testing.T) {
	var calls int

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if r.Method != "GET" {
			calls++

			w.Write([]byte(`{}`))

			return
		}

		if r.URL.Query().Get("includeGridData") == "true" {
			w.Write([]byte(`{"sheets":[{"data":[{"startRow":1,"startColumn":3,"rowData":[{"values":[{"dataValidation":{"condition":{"type":"BOOLEAN"}}}]}]}]}]}`))
			return
		}

		w.Write([]byte(dropdownBook))
	}))
	defer srv.Close()
	s := Service{Accounts: &provider{client: srv.Client()}, Endpoint: srv.URL + "/"}

	c, e := s.client(context.Background(), core.Account{}, true)
	if e != nil {
		t.Fatal(e)
	}
	var book api.Spreadsheet
	json.Unmarshal([]byte(dropdownBook), &book)
	source, _ := resolveRange(&book, "Tab!D2:D4")
	target, _ := resolveRange(&book, "Tab!A2:A4")

	_, e = validationCopyRequests(context.Background(), c, "book", &book, source, target, false)
	if e == nil || !strings.Contains(e.Error(), "ordinary cell validation") || calls != 0 {
		t.Fatal(e, calls)
	}
}

func TestValidationReadIncludesTableRulesAndCellPrecedence(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if r.URL.Query().Get("includeGridData") == "true" {
			if r.URL.Query().Get("ranges") != "Tab!A2:A3" {
				t.Error(r.URL.String())
			}

			w.Write([]byte(`{"sheets":[{"data":[{"startRow":1,"rowData":[{"values":[{"dataValidation":{"condition":{"type":"BOOLEAN"}}}]}]}]}]}`))

			return
		}

		w.Write([]byte(dropdownBook))
	}))
	defer srv.Close()
	s := Service{Accounts: &provider{client: srv.Client()}, Endpoint: srv.URL + "/"}

	out, e := s.ValidationRead(context.Background(), core.Access{}, ValidationReadInput{SpreadsheetID: "book", Range: "Tab!A2:A3"})
	if e != nil {
		t.Fatal(e)
	}

	if len(out.Cells) != 1 || out.Cells[0].Anchor != "Tab!A2" || out.Cells[0].Data.DataValidation.Condition.Type != "BOOLEAN" || len(out.TableRules) != 1 || out.TableRules[0].Range.EndRowIndex != 3 || out.TableRules[0].Rule.Condition.Type != "ONE_OF_LIST" || !strings.Contains(out.Precedence, "explicit cell rules override") {
		t.Fatal(out)
	}
}

func TestCopyPasteTransposeIsOneAtomicRequest(t *testing.T) {
	var writes int
	var batch api.BatchUpdateSpreadsheetRequest

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if r.Method == "GET" {
			w.Write([]byte(dropdownBook))
			return
		}

		writes++

		json.NewDecoder(r.Body).Decode(&batch)
		w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	s := Service{Accounts: &provider{client: srv.Client()}, Endpoint: srv.URL + "/"}

	_, e := s.CopyPaste(context.Background(), core.Access{}, CopyPasteInput{SpreadsheetID: "book", Source: "Tab!A2:A4", Dest: "Tab!D2:F2", Type: "DATA_VALIDATION", Transpose: true})
	if e != nil {
		t.Fatal(e)
	}

	if writes != 1 || len(batch.Requests) < 2 || batch.Requests[0].CopyPaste.PasteOrientation != "TRANSPOSE" || batch.Requests[0].CopyPaste.PasteType != "PASTE_DATA_VALIDATION" {
		t.Fatal(batch, writes)
	}

	for _, r := range batch.Requests[1:] {
		if r.SetDataValidation != nil && r.SetDataValidation.Rule != nil && r.SetDataValidation.Range.EndColumnIndex != 6 {
			t.Fatal(r.SetDataValidation.Range)
		}
	}
}

func TestOrdinaryValidationShorthandRetainsRuleFlags(t *testing.T) {
	var batch api.BatchUpdateSpreadsheetRequest
	var calls int

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if r.Method == "GET" {
			w.Write([]byte(dropdownBook))
			return
		}

		calls++

		json.NewDecoder(r.Body).Decode(&batch)
		w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	s := Service{Accounts: &provider{client: srv.Client()}, Endpoint: srv.URL + "/"}
	show := false

	_, e := s.validationMutate(context.Background(), core.Access{}, ValidationInput{SpreadsheetID: "book", Range: "Tab!D2:D4", Type: "NUMBER_BETWEEN", Values: []string{"1", "10"}, Strict: true, ShowCustomUI: &show, InputMessage: "1 through 10", FilteredRowsIncluded: true}, false)
	if e != nil {
		t.Fatal(e)
	}

	req := batch.Requests[0].SetDataValidation
	if req == nil || !req.Rule.Strict || req.Rule.ShowCustomUi || req.Rule.InputMessage != "1 through 10" || !req.FilteredRowsIncluded || len(req.Rule.Condition.Values) != 2 {
		t.Fatal(req)
	}

	if _, e = s.validationMutate(context.Background(), core.Access{}, ValidationInput{SpreadsheetID: "book", Range: "Tab!D2", Type: "NUMBER_BETWEEN", Values: []string{"1"}}, false); e == nil || calls != 1 {
		t.Fatal("invalid arity wrote provider", e, calls)
	}
}

func TestAppendCopiesTableValidationToActualUpdatedRange(t *testing.T) {
	var appends, copies int

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if r.Method == "GET" {
			w.Write([]byte(dropdownBook))
			return
		}

		if strings.HasSuffix(r.URL.Path, ":append") {
			appends++

			if r.URL.Query().Get("insertDataOption") != "INSERT_ROWS" || r.URL.Query().Get("valueInputOption") != "RAW" {
				t.Error(r.URL.String())
			}
			var body api.ValueRange
			json.NewDecoder(r.Body).Decode(&body)

			if len(body.Values) != 3 {
				t.Error(body)
			}

			w.Write([]byte(`{"updates":{"updatedRange":"Tab!D2:D4"}}`))

			return
		}

		copies++
		var body api.BatchUpdateSpreadsheetRequest
		json.NewDecoder(r.Body).Decode(&body)

		if len(body.Requests) < 2 || body.Requests[0].CopyPaste.Destination.StartColumnIndex != 3 {
			t.Error(body)
		}

		w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	s := Service{Accounts: &provider{client: srv.Client()}, Endpoint: srv.URL + "/"}

	_, e := s.Append(context.Background(), core.Access{}, UpdateInput{SpreadsheetID: "book", Range: "Tab!D:D", ValuesJSON: `[["one"],["two"],["three"]]`, Input: "RAW", Insert: "INSERT_ROWS", CopyValidationFrom: "Tab!A2:A4"})
	if e != nil || appends != 1 || copies != 1 {
		t.Fatal(e, appends, copies)
	}
}
