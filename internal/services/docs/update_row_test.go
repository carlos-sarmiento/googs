package docs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	api "google.golang.org/api/docs/v1"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
)

func TestUpdateSegmentPlanAndAtomicPageless(t *testing.T) {
	posts := 0
	var captured api.BatchUpdateDocumentRequest

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if r.Method == "GET" {
			w.Write([]byte(compositeDoc))
			return
		}

		posts++

		json.NewDecoder(r.Body).Decode(&captured)
		w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	s := Service{Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/"}

	reg := registry.New()
	if err := s.Register(reg); err != nil {
		t.Fatal(err)
	}
	op, _ := reg.Get("docs_update")

	raw := json.RawMessage(`{"account":"p","document_id":"doc","tab_id":"t","segment":"h","index":0,"text":"hi","plan_only":true}`)
	if err := op.Validate(raw); err != nil {
		t.Fatal(err)
	}

	if _, effect, err := op.Resolve(raw); err != nil || effect != "read" {
		t.Fatal(effect, err)
	}

	result, err := op.Invoke(context.Background(), core.Access{}, raw)
	if err != nil {
		t.Fatal(err)
	}
	plan := result.(*PlannedDocBatch)

	q := plan.Requests[0].InsertText
	if q.Location.SegmentId != "h" || q.Location.Index != 0 || q.Location.TabId != "t" || plan.RequiredRevisionID != "r1" || posts != 0 {
		t.Fatal(plan, posts)
	}

	b, _ := json.Marshal(q)
	if !strings.Contains(string(b), `"index":0`) {
		t.Fatal(string(b))
	}

	_, err = s.Update(context.Background(), core.Access{}, UpdateInput{DocumentID: "doc", Text: "new", At: "😀", MatchCase: true, Pageless: true})
	if err != nil {
		t.Fatal(err)
	}

	if posts != 1 || len(captured.Requests) != 3 || captured.Requests[0].DeleteContentRange.Range.EndIndex != 3 || captured.Requests[2].UpdateDocumentStyle.DocumentStyle.DocumentFormat.DocumentMode != "PAGELESS" || captured.WriteControl.RequiredRevisionId != "r1" {
		t.Fatal(captured, posts)
	}

	_, err = s.Update(context.Background(), core.Access{}, UpdateInput{DocumentID: "doc", Text: "new", At: "abc"})
	if err == nil {
		t.Fatal("ambiguous anchor accepted")
	}

	for _, in := range []UpdateInput{{DocumentID: "doc", Segment: "h", Markdown: true, Text: "**x**"}, {DocumentID: "doc", PlanOnly: true, Pageless: true, Text: "x"}, {DocumentID: "doc", PlanOnly: true, Markdown: true, Text: "x"}, {DocumentID: "doc", Tab: "t", TabID: "other", Text: "x"}} {
		if _, err = s.Update(context.Background(), core.Access{}, in); err == nil {
			t.Fatal("invalid mode accepted", in)
		}
	}

	if posts != 1 {
		t.Fatal(posts)
	}
}

func TestUpdateStagedPlanOwnershipAndApply(t *testing.T) {
	store, a := transferStore(t)
	text := "staged 😀"
	sum := sha256.Sum256([]byte(text))

	m, err := store.PrepareUpload(t.Context(), a, "docs.update", "docs", "text.txt", "text/plain", int64(len(text)), hex.EncodeToString(sum[:]))
	if err != nil {
		t.Fatal(err)
	}

	if _, err = store.Receive(context.Background(), m.ID, nil, strings.NewReader(text), func([32]byte) (core.Access, error) { return a, nil }); err != nil {
		t.Fatal(err)
	}
	posts := 0

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if r.Method == "GET" {
			w.Write([]byte(compositeDoc))
			return
		}

		posts++
		var b api.BatchUpdateDocumentRequest
		json.NewDecoder(r.Body).Decode(&b)

		if b.Requests[0].InsertText.Text != text {
			t.Error(b)
		}

		w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	s := Service{Transfers: store, Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/"}

	in := UpdateInput{DocumentID: "doc", UploadID: m.ID, PlanOnly: true}
	if _, err = s.Update(context.Background(), a, in); err != nil {
		t.Fatal(err)
	}

	if posts != 0 {
		t.Fatal(posts)
	}

	in.PlanOnly = false
	if _, err = s.Update(context.Background(), a, in); err != nil {
		t.Fatal(err)
	}

	if posts != 1 {
		t.Fatal(posts)
	}

	if f, _, err := store.OpenUpload(t.Context(), m.ID, a, "docs.update"); err == nil {
		f.Close()
		t.Fatal("upload not consumed")
	}
}

func rowFixture(revision string, rows int, second bool) *api.Document {
	build := func(start int64, label string) *api.StructuralElement {
		table := &api.Table{Rows: int64(rows), Columns: 2}
		for row := 0; row < rows; row++ {
			text := "\n"
			if row == 0 {
				text = label + "\n"
			}
			at := start + int64(row*10) + 3
			table.TableRows = append(table.TableRows, &api.TableRow{TableCells: []*api.TableCell{{Content: []*api.StructuralElement{paragraph(at, text)}}, {Content: []*api.StructuralElement{paragraph(at+4, "\n")}}}})
		}

		return &api.StructuralElement{StartIndex: start, EndIndex: start + int64(rows*10) + 4, Table: table}
	}

	content := []*api.StructuralElement{build(1, "1")}
	if second {
		content = append(content, build(100, "Other"))
	}

	content = append(content, paragraph(150, "\n"))

	return &api.Document{DocumentId: "doc", RevisionId: revision, Tabs: []*api.Tab{{TabProperties: &api.TabProperties{TabId: "t", Title: "Main"}, DocumentTab: &api.DocumentTab{Body: &api.Body{Content: content}}}}}
}

func TestRowInsertSelectorsAndReverseMultiTableBatch(t *testing.T) {
	for _, tc := range []struct {
		table, at string
		starts    []int64
		row       int64
		below     bool
	}{{"*", "end", []int64{100, 1}, 1, true}, {"text:1", "1", []int64{1}, 0, false}, {"-1", "-1", []int64{100}, 1, false}, {"Other", "end", []int64{100}, 1, true}} {
		t.Run(tc.table, func(t *testing.T) {
			posts := 0

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")

				if r.Method == "GET" {
					json.NewEncoder(w).Encode(rowFixture("r1", 2, true))
					return
				}

				posts++
				var b api.BatchUpdateDocumentRequest
				json.NewDecoder(r.Body).Decode(&b)

				if len(b.Requests) != len(tc.starts) || b.WriteControl.RequiredRevisionId != "r1" {
					t.Error(b)
					return
				}

				for i, q := range b.Requests {
					row := q.InsertTableRow
					if row.TableCellLocation.TableStartLocation.Index != tc.starts[i] || row.TableCellLocation.TableStartLocation.TabId != "t" || row.TableCellLocation.RowIndex != tc.row || row.InsertBelow != tc.below {
						t.Error(row)
					}
				}

				w.Write([]byte(`{}`))
			}))
			defer srv.Close()

			s := Service{Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/"}
			if _, err := s.InsertTableRow(context.Background(), core.Access{}, RowInsertInput{DocumentID: "doc", Table: tc.table, At: tc.at, Tab: "Main"}); err != nil {
				t.Fatal(err)
			}

			if posts != 1 {
				t.Fatal(posts)
			}
		})
	}
}

func TestRowInsertPopulatesFreshIndicesAndNeverRetriesPartial(t *testing.T) {
	for _, failure := range []string{"", "revision", "provider", "missing_revision"} {
		t.Run(failure, func(t *testing.T) {
			posts := 0

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")

				if r.Method == "GET" {
					rev, rows := "r1", 2
					if posts > 0 {
						rev, rows = "r2", 3
						if failure == "revision" {
							rev = "changed"
						}
					}

					json.NewEncoder(w).Encode(rowFixture(rev, rows, false))

					return
				}

				posts++
				var b api.BatchUpdateDocumentRequest
				json.NewDecoder(r.Body).Decode(&b)

				if posts == 1 {
					if b.Requests[0].InsertTableRow.TableCellLocation.RowIndex != 1 {
						t.Error(b)
					}

					if failure == "missing_revision" {
						w.Write([]byte(`{}`))
					} else {
						w.Write([]byte(`{"writeControl":{"requiredRevisionId":"r2"}}`))
					}

					return
				}

				if b.WriteControl.RequiredRevisionId != "r2" || len(b.Requests) != 2 || b.Requests[0].InsertText.Location.Index != 28 || b.Requests[0].InsertText.Text != "right" || b.Requests[1].InsertText.Location.Index != 24 || b.Requests[1].InsertText.Text != "**literal**" {
					t.Error(b)
				}

				if failure == "provider" {
					http.Error(w, "uncertain", 500)
					return
				}

				w.Write([]byte(`{}`))
			}))
			defer srv.Close()
			s := Service{Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/"}

			_, err := s.InsertTableRow(context.Background(), core.Access{}, RowInsertInput{DocumentID: "doc", Values: []string{"**literal**", "right"}})
			if failure == "" {
				if err != nil || posts != 2 {
					t.Fatal(err, posts)
				}
			} else {
				var before *core.BeforeEffectError
				if err == nil || errors.As(err, &before) {
					t.Fatal("partial effect misclassified", err)
				}

				want := 2
				if failure != "provider" {
					want = 1
				}

				if posts != want {
					t.Fatal(posts)
				}
			}
		})
	}
}

func TestRowInsertPreflightsAllTargetsValuesAndMergedBoundary(t *testing.T) {
	for _, mode := range []string{"columns", "multiple", "merged", "missing", "zero", "overflow", "ambiguous"} {
		t.Run(mode, func(t *testing.T) {
			posts := 0
			doc := rowFixture("r1", 2, true)
			in := RowInsertInput{DocumentID: "doc", Values: []string{"a", "b"}}

			switch mode {
			case "columns":
				in.Values = []string{"a"}
			case "multiple":
				in.Table = "*"
			case "merged":
				in.At = "2"
				doc.Tabs[0].DocumentTab.Body.Content[0].Table.TableRows[0].TableCells[0].TableCellStyle = &api.TableCellStyle{RowSpan: 2, ColumnSpan: 1}
			case "missing":
				in.Table = "nope"
			case "zero":
				in.At = "0"
			case "overflow":
				in.Table = strings.Repeat("9", 100)
			case "ambiguous":
				doc.Tabs[0].DocumentTab.Body.Content[1].Table.TableRows[0].TableCells[0].Content = []*api.StructuralElement{paragraph(103, "1\n")}
				in.Table = "text:1"
			}

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" {
					posts++
				}

				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode(doc)
			}))
			defer srv.Close()
			s := Service{Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/"}

			_, err := s.InsertTableRow(context.Background(), core.Access{}, in)
			if err == nil || posts != 0 {
				t.Fatal(fmt.Sprint(err), posts)
			}
		})
	}
}

func TestUpdateMarkdownResolvesHeadingAnchorsInsideInsertedRange(t *testing.T) {
	for _, failure := range []bool{false, true} {
		t.Run(fmt.Sprint(failure), func(t *testing.T) {
			posts := 0

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")

				if r.Method == "GET" {
					body := []*api.StructuralElement{paragraph(1, "old\n"), paragraph(5, "tail\n")}
					rev := "r1"

					if posts > 0 {
						heading := paragraph(1, "Head\n")
						heading.Paragraph.ParagraphStyle = &api.ParagraphStyle{NamedStyleType: "HEADING_1", HeadingId: "heading-id"}
						link := paragraph(6, "go\n")
						link.Paragraph.Elements[0].TextRun.TextStyle = &api.TextStyle{Link: &api.Link{Url: "#mine"}}
						tail := paragraph(10, "tail\n")
						tail.Paragraph.Elements[0].TextRun.TextStyle = &api.TextStyle{Link: &api.Link{Url: "#mine"}}
						body = []*api.StructuralElement{heading, link, paragraph(9, "\n"), tail}
						rev = "r2"
					}

					json.NewEncoder(w).Encode(&api.Document{DocumentId: "doc", RevisionId: rev, Tabs: []*api.Tab{{TabProperties: &api.TabProperties{TabId: "t"}, DocumentTab: &api.DocumentTab{Body: &api.Body{Content: body}}}}})

					return
				}

				posts++
				var b api.BatchUpdateDocumentRequest
				json.NewDecoder(r.Body).Decode(&b)

				if posts == 1 {
					for _, q := range b.Requests {
						if q.InsertText != nil && strings.Contains(q.InsertText.Text, "{#mine}") {
							t.Error("anchor syntax leaked into document")
						}
					}

					w.Write([]byte(`{"writeControl":{"requiredRevisionId":"r2"}}`))

					return
				}

				if len(b.Requests) != 1 || b.WriteControl.RequiredRevisionId != "r2" {
					t.Error(b)
					return
				}

				q := b.Requests[0].UpdateTextStyle
				if q.Range.StartIndex != 6 || q.Range.TabId != "t" || q.TextStyle.Link.Heading.Id != "heading-id" || q.TextStyle.Link.Heading.TabId != "t" {
					t.Error(q)
				}

				if failure {
					http.Error(w, "uncertain", 500)
					return
				}

				w.Write([]byte(`{}`))
			}))
			defer srv.Close()
			s := Service{Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/"}

			_, err := s.Update(context.Background(), core.Access{}, UpdateInput{DocumentID: "doc", Text: "# Head {#mine}\n\n[go](#mine)", Markdown: true, ReplaceRange: "1:4"})
			if failure {
				var before *core.BeforeEffectError
				if err == nil || errors.As(err, &before) {
					t.Fatal(err)
				}
			} else if err != nil {
				t.Fatal(err)
			}

			if posts != 2 {
				t.Fatal(posts)
			}
		})
	}
}
