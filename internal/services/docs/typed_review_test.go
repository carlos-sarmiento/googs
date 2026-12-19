package docs

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
)

func TestReviewedTypedOperationsPreserveNativeFields(t *testing.T) {
	cases := []struct{ name, operation, effect, request string }{
		{"docs_tabs_add", "addDocumentTab", "write", `{"tabProperties":{"title":"Child","index":2,"parentTabId":"parent","iconEmoji":"📌"}}`},
		{"docs_tabs_delete", "deleteTab", "destructive", `{"tabId":"tab"}`},
		{"docs_tabs_rename", "updateDocumentTabProperties", "write", `{"tabProperties":{"tabId":"tab","title":"Renamed"},"fields":"title"}`},
		{"docs_header_delete", "deleteHeader", "destructive", `{"headerId":"header","tabId":"tab"}`},
		{"docs_footer_delete", "deleteFooter", "destructive", `{"footerId":"footer","tabId":"tab"}`},
		{"docs_table_column_delete", "deleteTableColumn", "destructive", `{"tableCellLocation":{"tableStartLocation":{"index":10,"tabId":"tab"},"columnIndex":2,"rowIndex":1}}`},
		{"docs_table_row_delete", "deleteTableRow", "destructive", `{"tableCellLocation":{"tableStartLocation":{"index":10,"tabId":"tab"},"columnIndex":1,"rowIndex":2}}`},
		{"docs_table_column_insert", "insertTableColumn", "write", `{"tableCellLocation":{"tableStartLocation":{"index":10,"tabId":"tab"},"columnIndex":2,"rowIndex":1},"insertRight":true}`},
		{"docs_table_row_pin_header", "pinTableHeaderRows", "write", `{"tableStartLocation":{"index":10,"tabId":"tab"},"pinnedHeaderRowsCount":2}`},
		{"docs_table_row_style", "updateTableRowStyle", "write", `{"tableStartLocation":{"index":10,"tabId":"tab"},"rowIndices":[1,2],"tableRowStyle":{"minRowHeight":{"magnitude":24,"unit":"PT"},"preventOverflow":true},"fields":"minRowHeight,preventOverflow"}`},
		{"docs_table_merge", "mergeTableCells", "write", `{"tableRange":{"tableCellLocation":{"tableStartLocation":{"index":10,"tabId":"tab"},"columnIndex":1,"rowIndex":2},"rowSpan":2,"columnSpan":2}}`},
		{"docs_table_unmerge", "unmergeTableCells", "write", `{"tableRange":{"tableCellLocation":{"tableStartLocation":{"index":10,"tabId":"tab"},"columnIndex":1,"rowIndex":2},"rowSpan":1,"columnSpan":1}}`},
		{"docs_named_range_delete", "deleteNamedRange", "destructive", `{"name":"range-name","tabsCriteria":{"tabIds":["tab"]}}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var got map[string]any

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "POST" || !strings.HasSuffix(r.URL.Path, "/documents/doc:batchUpdate") {
					t.Error(r.Method, r.URL)
				}

				json.NewDecoder(r.Body).Decode(&got)
				w.Header().Set("Content-Type", "application/json")
				w.Write([]byte(`{"documentId":"doc"}`))
			}))
			defer srv.Close()
			s := Service{Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/"}

			reg := registry.New()
			if e := s.Register(reg); e != nil {
				t.Fatal(e)
			}

			op, ok := reg.Get(tc.name)
			if !ok || op.Effect != tc.effect || !op.MutatesProvider {
				t.Fatal("incorrect effect descriptor", tc.name)
			}

			input := json.RawMessage(`{"account":"personal","request_id":"request","document_id":"doc","required_revision_id":"r1","request":` + tc.request + `}`)
			if _, e := op.Invoke(context.Background(), core.Access{}, input); e != nil {
				t.Fatal(e)
			}
			var want map[string]any
			json.Unmarshal([]byte(`{"requests":[{"`+tc.operation+`":`+tc.request+`}],"writeControl":{"requiredRevisionId":"r1"}}`), &want)

			if !reflect.DeepEqual(got, want) {
				t.Fatalf("wire fields changed\ngot=%#v\nwant=%#v", got, want)
			}
		})
	}
}
