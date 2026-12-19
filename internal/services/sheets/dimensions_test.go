package sheets

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	api "google.golang.org/api/sheets/v4"

	"github.com/carlos-sarmiento/googs/internal/core"
)

func TestDimensionOperationsPreserveTablesAndInheritance(t *testing.T) {
	var writes []api.BatchUpdateSpreadsheetRequest

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if r.Method == "GET" {
			w.Write([]byte(dropdownBook))
			return
		}
		var b api.BatchUpdateSpreadsheetRequest
		json.NewDecoder(r.Body).Decode(&b)
		writes = append(writes, b)

		w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	s := Service{Accounts: &provider{client: srv.Client()}, Endpoint: srv.URL + "/"}
	ctx := context.Background()
	a := core.Access{}
	count := int64(2)

	inherit := false
	for _, tc := range []struct {
		kind string
		in   DimensionInput
	}{
		{"insert", DimensionInput{SpreadsheetID: "book", Sheet: "Tab", Dimension: "rows", Start: 2, Count: &count, After: true, InheritFromBefore: &inherit}},
		{"delete", DimensionInput{SpreadsheetID: "book", Range: "Tab!3:3", Dimension: "ROWS"}},
		{"COLUMNS", DimensionInput{SpreadsheetID: "book", Range: "Tab!B:D", Pixels: 80}},
		{"ROWS", DimensionInput{SpreadsheetID: "book", Range: "Tab!1:3", Auto: true}},
	} {
		if _, e := s.dimension(ctx, a, tc.in, tc.kind); e != nil {
			t.Fatal(tc.kind, e)
		}
	}

	if len(writes) != 4 {
		t.Fatal(writes)
	}

	insert := writes[0].Requests[0].InsertDimension
	if insert.Range.StartIndex != 2 || insert.Range.EndIndex != 4 || insert.InheritFromBefore {
		t.Fatal(insert)
	}

	if len(writes[1].Requests) != 2 || writes[1].Requests[0].DeleteDimension.Range.StartIndex != 2 || writes[1].Requests[1].UpdateTable.Table.Range.EndRowIndex != 3 {
		t.Fatal(writes[1])
	}

	resize := writes[2].Requests[0].UpdateDimensionProperties
	if resize.Properties.PixelSize != 80 || resize.Range.Dimension != "COLUMNS" || resize.Range.StartIndex != 1 || resize.Range.EndIndex != 4 {
		t.Fatal(resize)
	}

	auto := writes[3].Requests[0].AutoResizeDimensions
	if auto.Dimensions.Dimension != "ROWS" || auto.Dimensions.EndIndex != 3 {
		t.Fatal(auto)
	}

	for _, in := range []DimensionInput{{SpreadsheetID: "book", Range: "Tab", Dimension: "ROWS", Start: 1, End: 20}, {SpreadsheetID: "book", Range: "Tab!1:4", Dimension: "ROWS"}} {
		if _, e := s.dimension(ctx, a, in, "delete"); e == nil {
			t.Fatal("unsafe deletion accepted")
		}
	}

	inherit = true
	if _, e := s.dimension(ctx, a, DimensionInput{SpreadsheetID: "book", Sheet: "Tab", Dimension: "rows", Start: 1, InheritFromBefore: &inherit}, "insert"); e == nil {
		t.Fatal("invalid inheritance accepted")
	}

	out, e := s.dimension(ctx, a, DimensionInput{SpreadsheetID: "book", Range: "Tab!B:D", Auto: true, PlanOnly: true}, "COLUMNS")
	if e != nil || out.Applied || len(writes) != 4 {
		t.Fatal(out, e, len(writes))
	}
}
