package docs

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	api "google.golang.org/api/docs/v1"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/parity"
	"github.com/carlos-sarmiento/googs/internal/registry"
)

func TestTableStyleWidthAndSectionWireContracts(t *testing.T) {
	var batch api.BatchUpdateDocumentRequest
	posts := 0

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			w.Write([]byte(inspectedDocument()))
			return
		}

		posts++

		json.NewDecoder(r.Body).Decode(&batch)
		w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	s := Service{Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/"}
	ctx := context.Background()
	a := core.Access{}
	style := CellStyleInput{DocumentID: "doc", Tab: "First", TableIndex: -1, Row: 1, Col: 1, BackgroundColor: "#123", BorderAll: "1pt,#000,DASH", BorderTop: "2pt,#f00,DOT", PaddingAll: "1in", PaddingLeft: "0", ContentAlign: "middle", TextColor: "#345", Bold: true, Italic: true, Underline: true, PlanOnly: true}

	p, e := s.CellStyle(ctx, a, style)
	if e != nil || posts != 0 || len(p.Requests) != 2 || p.RequiredRevisionID != "revision-1" {
		t.Fatal(p, e)
	}

	c := p.Requests[0].UpdateTableCellStyle
	if c.TableRange.RowSpan != 1 || c.TableRange.ColumnSpan != 1 || c.TableRange.TableCellLocation.TableStartLocation.TabId != "first" || c.TableCellStyle.PaddingLeft.Magnitude != 0 || c.TableCellStyle.PaddingRight.Magnitude != 72 || c.TableCellStyle.BorderTop.Width.Magnitude != 2 || c.TableCellStyle.BorderBottom.DashStyle != "DASH" || c.TableCellStyle.ContentAlignment != "MIDDLE" {
		t.Fatal(c)
	}

	text := p.Requests[1].UpdateTextStyle
	if text.Range.StartIndex != 11 || text.Range.EndIndex != 12 || !text.TextStyle.Bold || !text.TextStyle.Italic || !text.TextStyle.Underline {
		t.Fatal(text)
	}

	style.PlanOnly = false
	if _, e = s.CellStyle(ctx, a, style); e != nil || posts != 1 || batch.WriteControl.RequiredRevisionId != "revision-1" {
		t.Fatal(e, batch)
	}

	style.RowSpan = 2
	if _, e = s.CellStyle(ctx, a, style); e == nil || posts != 1 {
		t.Fatal("invalid span applied")
	}
	width := ColumnWidthInput{DocumentID: "doc", Tab: "First", TableIndex: -1, Col: 1, Width: 45, PlanOnly: true}

	p, e = s.ColumnWidth(ctx, a, width)
	if e != nil {
		t.Fatal(e)
	}

	w := p.Requests[0].UpdateTableColumnProperties
	if w.ColumnIndices[0] != 0 || w.TableColumnProperties.Width.Magnitude != 45 || w.Fields != "width,widthType" {
		t.Fatal(w)
	}
	width.Col = 0
	width.Width = 0
	width.EvenlyDistributed = true

	width.PlanOnly = false
	if _, e = s.ColumnWidth(ctx, a, width); e != nil {
		t.Fatal(e)
	}

	w = batch.Requests[0].UpdateTableColumnProperties
	if len(w.ColumnIndices) != 0 || w.Fields != "widthType" || w.TableColumnProperties.WidthType != "EVENLY_DISTRIBUTED" {
		t.Fatal(w)
	}
	section := SectionColumnsInput{DocumentID: "doc", InsertPlacement: InsertPlacement{Tab: "Second", At: "X", MatchCase: true}, Count: 2, Separator: "between", PlanOnly: true}

	p, e = s.SectionColumns(ctx, a, section)
	if e != nil {
		t.Fatal(e)
	}

	q := p.Requests[0].UpdateSectionStyle
	if q.Range.StartIndex != 3 || q.Range.EndIndex != 4 || q.Range.TabId != "second" || len(q.SectionStyle.ColumnProperties) != 2 || q.SectionStyle.ColumnSeparatorStyle != "BETWEEN_EACH_COLUMN" {
		t.Fatal(q)
	}
	section.At = ""
	section.MatchCase = false
	section.AtEnd = true
	section.PlanOnly = false
	section.Count = 1

	section.Separator = "none"
	if _, e = s.SectionColumns(ctx, a, section); e != nil {
		t.Fatal(e)
	}
	r := registry.New()
	s.Register(r)

	for _, name := range []string{"docs_cell_style", "docs_table_column_width", "docs_section_columns"} {
		d, _ := r.Get(name)

		_, effect, e := d.Resolve(json.RawMessage(`{"plan_only":true}`))
		if e != nil || effect != "read" || !d.MutatesProvider || d.Preflight == nil {
			t.Fatal(name, e)
		}
	}
}

func TestTableParityReviewsMatchSchema(t *testing.T) {
	b, e := os.ReadFile("../../../testdata/parity-evidence/docs-table-parity-reviews.json")
	if e != nil {
		t.Fatal(e)
	}
	var reviews map[string]parity.Review
	json.Unmarshal(b, &reviews)

	b, e = os.ReadFile("../../../testdata/parity-evidence/operation-inventory.json")
	if e != nil {
		t.Fatal(e)
	}
	var inv parity.Inventory
	json.Unmarshal(b, &inv)

	r := registry.New()
	if e = (&Service{}).Register(r); e != nil {
		t.Fatal(e)
	}

	report, e := parity.Analyze(inv, r, reviews)
	if e != nil {
		t.Fatal(e)
	}

	for _, row := range report.Operations {
		if _, ok := reviews[row.ID]; ok && row.State != "qualified" {
			t.Fatal(row.ID, strings.Join(row.Gaps, ","))
		}
	}

	if report.Qualified != len(reviews) {
		t.Fatal(report.Qualified, len(reviews))
	}
}
