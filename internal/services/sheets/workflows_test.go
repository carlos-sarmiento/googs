package sheets

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	api "google.golang.org/api/sheets/v4"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
	"github.com/carlos-sarmiento/googs/internal/transfers"
)

func TestUpdateValidationThenFormulaError(t *testing.T) {
	var sequence []string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		switch {
		case r.Method == "GET" && r.URL.Query().Get("includeGridData") == "true":
			sequence = append(sequence, "verify")

			w.Write([]byte(`{"sheets":[{"properties":{"title":"Tab"},"data":[{"startColumn":2,"rowData":[{"values":[{"effectiveValue":{"errorValue":{"type":"DIVIDE_BY_ZERO"}}}]}]}]}]}`))
		case r.Method == "GET":
			sequence = append(sequence, "resolve")

			w.Write([]byte(`{"sheets":[{"properties":{"sheetId":7,"title":"Tab"}}],"namedRanges":[{"name":"Validation","range":{"sheetId":7,"startRowIndex":1,"endRowIndex":2,"startColumnIndex":2,"endColumnIndex":3}}]}`))
		case r.Method == "PUT":
			sequence = append(sequence, "write")

			w.Write([]byte(`{"updatedRange":"Tab!C1"}`))
		default:
			sequence = append(sequence, "copy")

			var b api.BatchUpdateSpreadsheetRequest
			if e := json.NewDecoder(r.Body).Decode(&b); e != nil {
				t.Error(e)
			}

			if len(b.Requests) != 1 || b.Requests[0].CopyPaste == nil || b.Requests[0].CopyPaste.PasteType != "PASTE_DATA_VALIDATION" || b.Requests[0].CopyPaste.Destination.SheetId != 7 {
				t.Errorf("bad copy: %#v", b.Requests)
			}

			w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()
	s := Service{Accounts: &provider{client: srv.Client()}, Endpoint: srv.URL + "/"}

	out, e := s.Update(context.Background(), core.Access{}, UpdateInput{SpreadsheetID: "book", Range: "Tab!C1", Values: [][]any{{"=1/0"}}, CopyValidationFrom: "Validation", FailOnFormulaError: true})
	if e == nil || !strings.Contains(e.Error(), "Tab!C1") || out == nil {
		t.Fatal(out, e)
	}

	if strings.Join(sequence, ",") != "resolve,write,copy,verify" {
		t.Fatal(sequence)
	}
}

func TestCreateParentPartialFailureRetainsID(t *testing.T) {
	var creates int

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if r.Method == "POST" {
			creates++

			w.Write([]byte(`{"spreadsheetId":"created-book"}`))

			return
		}

		if r.Method == "GET" {
			w.Write([]byte(`{"parents":["root"]}`))
			return
		}

		if r.URL.Query().Get("addParents") != "folder" || r.URL.Query().Get("removeParents") != "root" {
			t.Error(r.URL.String())
		}

		w.WriteHeader(403)
		w.Write([]byte(`{"error":{"code":403,"message":"denied"}}`))
	}))
	defer srv.Close()
	s := Service{Accounts: &provider{client: srv.Client()}, Endpoint: srv.URL + "/", DriveEndpoint: srv.URL + "/"}

	out, e := s.Create(context.Background(), core.Access{}, CreateInput{Title: "new", Parent: "folder"})
	if creates != 1 || out == nil || out.SpreadsheetId != "created-book" || e == nil || !strings.Contains(e.Error(), "do not repeat") {
		t.Fatal(out, e, creates)
	}
}

func TestLiteralBatchAliases(t *testing.T) {
	var bodies []map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		bodies = append(bodies, body)

		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	s := Service{Accounts: &provider{client: srv.Client()}, Endpoint: srv.URL + "/"}
	if _, e := s.BatchValues(context.Background(), core.Access{}, BatchValuesInput{SpreadsheetID: "id", DataJSON: `[{"range":"Tab!A1","values":[[1]]}]`, Input: "RAW", IncludeValuesInResponse: true, ResponseRender: "FORMULA", ResponseDateTimeRender: "FORMATTED_STRING"}); e != nil {
		t.Fatal(e)
	}

	if _, e := s.Batch(context.Background(), core.Access{}, BatchInput{SpreadsheetID: "id", RequestsJSON: `[{"addSheet":{"properties":{"title":"new"}}}]`}); e != nil {
		t.Fatal(e)
	}

	if len(bodies) != 2 || bodies[0]["data"] == nil || bodies[0]["valueInputOption"] != "RAW" || bodies[0]["includeValuesInResponse"] != true || bodies[0]["responseValueRenderOption"] != "FORMULA" || bodies[0]["responseDateTimeRenderOption"] != "FORMATTED_STRING" || bodies[1]["requests"] == nil {
		t.Fatal(bodies)
	}

	if e := (BatchInput{SpreadsheetID: "id", RequestsJSON: "@/etc/passwd"}).Validate(); e == nil {
		t.Fatal("filesystem alias accepted")
	}
}

func TestOwnedStagedValuesConsumedOrRestored(t *testing.T) {
	store, e := transfers.Open(t.TempDir(), "https://googs.example", transfers.DefaultLimits())
	if e != nil {
		t.Fatal(e)
	}
	defer store.Close()
	a := core.Access{Account: core.Account{Subject: "subject"}, Principal: core.Principal{AgentID: "agent", SessionFingerprint: "session"}, ExpiresAt: time.Now().Add(time.Hour)}
	stage := func(data string) string {
		t.Helper()
		sum := sha256.Sum256([]byte(data))

		m, stageErr := store.PrepareUpload(t.Context(), a, "sheets.update", "sheets", "values.json", "application/json", int64(len(data)), hex.EncodeToString(sum[:]))
		if stageErr != nil {
			t.Fatal(stageErr)
		}

		if _, stageErr = store.Receive(context.Background(), m.ID, nil, bytes.NewBufferString(data), func([32]byte) (core.Access, error) { return a, nil }); stageErr != nil {
			t.Fatal(stageErr)
		}

		return m.ID
	}
	var calls int

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++

		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"updatedRange":"Tab!A1"}`))
	}))
	defer srv.Close()
	s := Service{Accounts: &provider{client: srv.Client()}, Transfers: store, Endpoint: srv.URL + "/"}

	good := stage(`[["hello"]]`)
	if _, e = s.Update(context.Background(), a, UpdateInput{SpreadsheetID: "id", Range: "Tab!A1", UploadID: good}); e != nil {
		t.Fatal(e)
	}

	if _, _, e = store.OpenUpload(t.Context(), good, a, "sheets.update"); e == nil {
		t.Fatal("consumed handle reusable")
	}

	bad := stage(`[[{"bad":true}]]`)
	if _, e = s.Update(context.Background(), a, UpdateInput{SpreadsheetID: "id", Range: "Tab!A1", UploadID: bad}); e == nil {
		t.Fatal("bad cells accepted")
	}

	f, _, e := store.OpenUpload(t.Context(), bad, a, "sheets.update")
	if e != nil {
		t.Fatal("no-effect failure did not restore", e)
	}

	f.Close()
	store.FinishUpload(t.Context(), bad, a, false, true)

	wrong := stage(`[[1]]`)
	if _, e = s.Append(context.Background(), a, UpdateInput{SpreadsheetID: "id", Range: "Tab!A1", UploadID: wrong}); e == nil {
		t.Fatal("wrong operation accepted")
	}

	if calls != 1 {
		t.Fatal("unexpected provider writes", calls)
	}
}

func TestA1ShorthandAndRejectIgnoredFields(t *testing.T) {
	var writes int

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if r.Method == "GET" {
			w.Write([]byte(`{"sheets":[{"properties":{"sheetId":4,"title":"Tab"}}]}`))
			return
		}

		writes++
		var b api.BatchUpdateSpreadsheetRequest
		json.NewDecoder(r.Body).Decode(&b)

		g := b.Requests[0].UnmergeCells.Range
		if g.SheetId != 4 || g.StartRowIndex != 1 || g.EndRowIndex != 3 || g.StartColumnIndex != 1 || g.EndColumnIndex != 4 {
			t.Error(g)
		}

		w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	s := Service{Accounts: &provider{client: srv.Client()}, Endpoint: srv.URL + "/"}

	r := registry.New()
	if e := s.Register(r); e != nil {
		t.Fatal(e)
	}

	op, _ := r.Get("sheets_unmerge")
	if _, e := op.Invoke(context.Background(), core.Access{}, json.RawMessage(`{"account":"personal","request_id":"id","spreadsheet_id":"book","range":"Tab!B2:D3"}`)); e != nil {
		t.Fatal(e)
	}

	if _, e := op.Invoke(context.Background(), core.Access{}, json.RawMessage(`{"account":"personal","request_id":"id","spreadsheet_id":"book","range":"Tab!B2:D3","request":{"range":{"sheetId":4}}}`)); e == nil {
		t.Fatal("ambiguous ranges accepted")
	}

	clearOp, _ := r.Get("sheets_validation_clear")
	if _, e := clearOp.Invoke(context.Background(), core.Access{}, json.RawMessage(`{"account":"personal","request_id":"id","spreadsheet_id":"book","request":{"range":{"sheetId":4},"rule":{"strict":true}}}`)); e == nil {
		t.Fatal("ignored rule accepted")
	}

	if writes != 1 {
		t.Fatal(writes)
	}
}

func TestDelimitedInputPreservesQuotedCells(t *testing.T) {
	rows, e := parseTextValues("\"a,b\",\"line\nnext\"\n1,2\n", "csv")
	if e != nil || len(rows) != 2 || rows[0][0] != "a,b" || rows[0][1] != "line\nnext" {
		t.Fatal(rows, e)
	}

	if _, e = parseTextValues("\"unterminated", "csv"); e == nil {
		t.Fatal("bad CSV accepted")
	}
}

func TestBatchValuesOwnedUploadAndOptions(t *testing.T) {
	store, e := transfers.Open(t.TempDir(), "https://googs.example", transfers.DefaultLimits())
	if e != nil {
		t.Fatal(e)
	}
	defer store.Close()
	a := core.Access{Account: core.Account{Subject: "subject"}, Principal: core.Principal{AgentID: "agent", SessionFingerprint: "session"}, ExpiresAt: time.Now().Add(time.Hour)}
	data := `[{"range":"Tab!A1","values":[["staged"]]}]`
	sum := sha256.Sum256([]byte(data))

	m, e := store.PrepareUpload(t.Context(), a, "sheets.batch-update", "sheets", "data.json", "application/json", int64(len(data)), hex.EncodeToString(sum[:]))
	if e != nil {
		t.Fatal(e)
	}

	if _, e = store.Receive(context.Background(), m.ID, nil, bytes.NewBufferString(data), func([32]byte) (core.Access, error) { return a, nil }); e != nil {
		t.Fatal(e)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body api.BatchUpdateValuesRequest
		json.NewDecoder(r.Body).Decode(&body)

		if len(body.Data) != 1 || body.Data[0].Values[0][0] != "staged" || body.ValueInputOption != "RAW" {
			t.Error(body)
		}

		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"totalUpdatedCells":1}`))
	}))
	defer srv.Close()
	s := Service{Accounts: &provider{client: srv.Client()}, Transfers: store, Endpoint: srv.URL + "/"}

	out, e := s.BatchValues(context.Background(), a, BatchValuesInput{SpreadsheetID: "book", UploadID: m.ID, Input: "RAW"})
	if e != nil || out.TotalUpdatedCells != 1 {
		t.Fatal(out, e)
	}

	if _, _, e = store.OpenUpload(t.Context(), m.ID, a, "sheets.batch-update"); e == nil {
		t.Fatal("consumed batch input reusable")
	}
}
