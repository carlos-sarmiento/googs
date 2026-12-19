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

func TestTableAppendAndClearPreserveBoundsAndFooter(t *testing.T) {
	var writes int
	book := strings.Replace(dropdownBook, `"tableId":"table"`, `"tableId":"table","name":"Named","rowsProperties":{"footerColorStyle":{"rgbColor":{"red":1}}}`, 1)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if r.Method == "GET" {
			w.Write([]byte(book))
			return
		}

		writes++

		if strings.HasSuffix(r.URL.Path, ":append") {
			if !strings.Contains(r.URL.Path, "Tab!A1:B4") || r.URL.Query().Get("valueInputOption") != "RAW" || r.URL.Query().Get("insertDataOption") != "INSERT_ROWS" {
				t.Error(r.URL.String())
			}
			var values api.ValueRange
			json.NewDecoder(r.Body).Decode(&values)

			if len(values.Values) != 1 || values.Values[0][0] != "=literal" {
				t.Error(values)
			}

			w.Write([]byte(`{"updates":{"updatedRange":"Tab!A4:B4"}}`))

			return
		}

		if !strings.Contains(r.URL.Path, "Tab!A2:B3:clear") {
			t.Error("header or footer was included", r.URL.Path)
		}

		w.Write([]byte(`{"clearedRange":"Tab!A2:B3"}`))
	}))
	defer srv.Close()
	s := Service{Accounts: &provider{client: srv.Client()}, Endpoint: srv.URL + "/"}
	a := core.Access{}

	ctx := context.Background()
	if _, e := s.TableAppend(ctx, a, TableAppendInput{SpreadsheetID: "book", TableID: "Named", ValuesJSON: `[["=literal",1]]`, Input: "RAW"}); e != nil {
		t.Fatal(e)
	}

	if _, e := s.clearTable(ctx, a, TableClearInput{SpreadsheetID: "book", TableID: "Named"}); e != nil {
		t.Fatal(e)
	}

	if _, e := s.TableAppend(ctx, a, TableAppendInput{SpreadsheetID: "book", TableID: "Named", Values: [][]any{{"too", "many", "cells"}}}); e == nil {
		t.Fatal("overwide rows accepted")
	}

	if writes != 2 {
		t.Fatal(writes)
	}
}
