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

func TestChartCreateResolvesAnchorsSizesAndZeroSheetIDs(t *testing.T) {
	for _, hasZero := range []bool{false, true} {
		t.Run(map[bool]string{false: "no-sheet-zero", true: "preserve-real-zero"}[hasZero], func(t *testing.T) {
			var writes int
			var submitted api.BatchUpdateSpreadsheetRequest

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")

				if r.Method == "GET" {
					extra := ""
					if hasZero {
						extra = `,{"properties":{"sheetId":0,"title":"Zero"}}`
					}

					w.Write([]byte(`{"sheets":[{"properties":{"sheetId":2,"title":"Tab"}}` + extra + `]}`))

					return
				}

				writes++

				json.NewDecoder(r.Body).Decode(&submitted)
				w.Write([]byte(`{}`))
			}))
			defer srv.Close()
			s := Service{Accounts: &provider{client: srv.Client()}, Endpoint: srv.URL + "/"}
			width, height := int64(800), int64(400)
			in := ChartCreateInput{SpreadsheetID: "book", SpecJSON: `{"title":"Chart","basicChart":{"chartType":"LINE","domains":[{"domain":{"sourceRange":{"sources":[{"sheetId":0,"startRowIndex":0,"endRowIndex":4,"startColumnIndex":0,"endColumnIndex":1}]}}}]}}`, Sheet: "Tab", Anchor: "E10", Width: &width, Height: &height, PlanOnly: true}

			plan, e := s.ChartCreate(context.Background(), core.Access{}, in)
			if e != nil || plan.Applied || writes != 0 {
				t.Fatal(plan, e, writes)
			}

			in.PlanOnly = false
			if _, e = s.ChartCreate(context.Background(), core.Access{}, in); e != nil {
				t.Fatal(e)
			}
			chart := submitted.Requests[0].AddChart.Chart

			position := chart.Position.OverlayPosition
			if position.AnchorCell.SheetId != 2 || position.AnchorCell.RowIndex != 9 || position.AnchorCell.ColumnIndex != 4 || position.WidthPixels != 800 || position.HeightPixels != 400 {
				t.Fatal(position)
			}

			want := int64(2)
			if hasZero {
				want = 0
			}

			if chart.Spec.BasicChart.Domains[0].Domain.SourceRange.Sources[0].SheetId != want {
				t.Fatal(chart.Spec)
			}

			in.Anchor = "invalid"
			if _, e = s.ChartCreate(context.Background(), core.Access{}, in); e == nil || writes != 1 {
				t.Fatal("invalid anchor mutated", e, writes)
			}
		})
	}
}
