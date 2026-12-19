package docs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	api "google.golang.org/api/docs/v1"

	"github.com/carlos-sarmiento/googs/internal/core"
)

const compositeDoc = `{"documentId":"doc","revisionId":"r1","tabs":[{"documentTab":{"body":{"content":[{"startIndex":0,"endIndex":1,"sectionBreak":{}},{"startIndex":1,"endIndex":12,"paragraph":{"elements":[{"startIndex":1,"endIndex":12,"textRun":{"content":"😀abc abc\n"}}]}}]},"headers":{"h":{"content":[{"startIndex":0,"endIndex":2,"paragraph":{"elements":[{"startIndex":0,"endIndex":2,"textRun":{"content":"x\n"}}]}}]}}},"tabProperties":{"tabId":"t","title":"Main"}}]}`

func TestCompositeSegmentCreationAndPartialFailure(t *testing.T) {
	for _, kind := range []string{"header", "footer", "footnote"} {
		for _, fail := range []bool{false, true} {
			t.Run(kind+map[bool]string{false: "Success", true: "Partial"}[fail], func(t *testing.T) {
				posts := 0

				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")

					if r.Method == "GET" {
						w.Write([]byte(compositeDoc))
						return
					}

					posts++

					var b api.BatchUpdateDocumentRequest
					if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
						t.Error(err)
					}

					if posts == 1 {
						if b.WriteControl.RequiredRevisionId != "r1" {
							t.Error(b.WriteControl)
						}

						q := b.Requests[0]
						if kind == "header" && (q.CreateHeader == nil || q.CreateHeader.SectionBreakLocation.TabId != "t") {
							t.Error(q)
						}

						if kind == "footer" && (q.CreateFooter == nil || q.CreateFooter.SectionBreakLocation.TabId != "t") {
							t.Error(q)
						}

						if kind == "footnote" && (q.CreateFootnote == nil || q.CreateFootnote.Location.Index != 1) {
							t.Error(q)
						}
						key := map[string]string{"header": "createHeader", "footer": "createFooter", "footnote": "createFootnote"}[kind]
						w.Write([]byte(`{"replies":[{"` + key + `":{"` + kind + `Id":"new"}}],"writeControl":{"requiredRevisionId":"r2"}}`))

						return
					}

					if b.WriteControl.RequiredRevisionId != "r2" || b.Requests[0].InsertText.Text != "hello" || b.Requests[0].InsertText.EndOfSegmentLocation.SegmentId != "new" || b.Requests[0].InsertText.EndOfSegmentLocation.TabId != "t" {
						t.Error(b)
					}

					if fail {
						http.Error(w, "failed", 500)
						return
					}

					w.Write([]byte(`{"replies":[{}]}`))
				}))
				defer srv.Close()
				s := Service{Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/"}

				_, err := s.createSegment(context.Background(), core.Access{}, SegmentCreateInput{DocumentID: "doc", InsertPlacement: InsertPlacement{At: "😀", MatchCase: true}, Text: "hello"}, kind)
				if fail {
					var before *core.BeforeEffectError
					if err == nil || errors.As(err, &before) {
						t.Fatal("partial mutation was retryable", err)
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
}

func TestCompositeInsertPlansAnchorsAndSegments(t *testing.T) {
	posts := 0

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			posts++

			t.Error("unexpected write")
		}

		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(compositeDoc))
	}))
	defer srv.Close()
	s := Service{Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/"}

	_, err := s.Insert(context.Background(), core.Access{}, InsertInput{DocumentID: "doc", InsertPlacement: InsertPlacement{At: "abc"}, Content: "hi", PlanOnly: true})
	if err == nil {
		t.Fatal("ambiguous anchor accepted")
	}
	n := 2

	plan, err := s.Insert(context.Background(), core.Access{}, InsertInput{DocumentID: "doc", InsertPlacement: InsertPlacement{At: "abc", Occurrence: &n, MatchCase: true, Tab: "Main"}, Content: "hi", PlanOnly: true})
	if err != nil {
		t.Fatal(err)
	}

	if plan.Applied || plan.RequiredRevisionID != "r1" || plan.Requests[0].InsertText.Location.Index != 7 {
		t.Fatal(plan)
	}
	zero := int64(0)

	plan, err = s.Insert(context.Background(), core.Access{}, InsertInput{DocumentID: "doc", InsertPlacement: InsertPlacement{Index: &zero, TabID: "t"}, Segment: "h", Content: "**bold**", Markdown: true, PlanOnly: true})
	if err != nil {
		t.Fatal(err)
	}

	if plan.Requests[0].InsertText.Location.SegmentId != "h" || plan.Requests[0].InsertText.Location.Index != 0 {
		t.Fatal(plan)
	}
	found := false

	for _, r := range plan.Requests {
		if r.UpdateTextStyle != nil {
			found = true

			if r.UpdateTextStyle.Range.SegmentId != "h" {
				t.Fatal(r)
			}
		}
	}

	if !found || posts != 0 {
		t.Fatal(found, posts)
	}
}

func TestCompositeTableValuesUseFreshReverseIndices(t *testing.T) {
	posts := 0

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if r.Method == "GET" {
			if posts == 0 {
				w.Write([]byte(compositeDoc))
			} else {
				w.Write([]byte(`{"documentId":"doc","revisionId":"r2","tabs":[{"tabProperties":{"tabId":"t"},"documentTab":{"body":{"content":[{"startIndex":2,"endIndex":20,"table":{"tableRows":[{"tableCells":[{"content":[{"startIndex":4,"endIndex":5,"paragraph":{}}]},{"content":[{"startIndex":7,"endIndex":8,"paragraph":{}}]}]}]}},{"startIndex":21,"endIndex":25,"table":{"tableRows":[]}}]}}}]}`))
			}

			return
		}

		posts++
		var b api.BatchUpdateDocumentRequest
		json.NewDecoder(r.Body).Decode(&b)

		if posts == 1 {
			if b.Requests[0].InsertTable.Location.Index != 1 || b.Requests[0].InsertTable.Columns != 2 {
				t.Error(b)
			}

			w.Write([]byte(`{"writeControl":{"requiredRevisionId":"r2"}}`))

			return
		}

		if b.WriteControl.RequiredRevisionId != "r2" {
			t.Error(b.WriteControl)
		}
		var indices []int64
		bold := false

		for _, q := range b.Requests {
			if q.InsertText != nil {
				indices = append(indices, q.InsertText.Location.Index)
			}

			if q.UpdateTextStyle != nil && q.UpdateTextStyle.TextStyle.Bold {
				bold = true
			}
		}

		if len(indices) != 2 || indices[0] != 7 || indices[1] != 4 || !bold {
			t.Error(indices, bold)
		}

		w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	s := Service{Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/"}
	one := int64(1)

	in := TableCreateInput{DocumentID: "doc", InsertPlacement: InsertPlacement{Index: &one}, Rows: 1, Cols: 2, Values: [][]string{{"a", "b"}}}
	if _, err := s.InsertTable(context.Background(), core.Access{}, in); err != nil {
		t.Fatal(err)
	}

	if posts != 2 {
		t.Fatal(posts)
	}

	in.Values = [][]string{{"a"}}
	if _, err := s.InsertTable(context.Background(), core.Access{}, in); err == nil {
		t.Fatal("bad dimensions accepted")
	}

	if posts != 2 {
		t.Fatal(posts)
	}
}

func TestCompositeStagedTextPlanAndPartialOwnership(t *testing.T) {
	for _, op := range []string{"docs.insert", "docs.header.create", "docs.footer.create", "docs.insert-footnote"} {
		t.Run(op, func(t *testing.T) {
			store, a := transferStore(t)
			data := "hello"
			sum := sha256.Sum256([]byte(data))

			m, err := store.PrepareUpload(t.Context(), a, op, "docs", "input.txt", "text/plain", int64(len(data)), hex.EncodeToString(sum[:]))
			if err != nil {
				t.Fatal(err)
			}

			if _, err = store.Receive(context.Background(), m.ID, nil, strings.NewReader(data), func([32]byte) (core.Access, error) { return a, nil }); err != nil {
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
				if posts == 1 {
					key, id := "createHeader", "headerId"
					if op == "docs.footer.create" {
						key, id = "createFooter", "footerId"
					}

					if op == "docs.insert-footnote" {
						key, id = "createFootnote", "footnoteId"
					}

					w.Write([]byte(`{"replies":[{"` + key + `":{"` + id + `":"new"}}],"writeControl":{"requiredRevisionId":"r2"}}`))

					return
				}

				http.Error(w, "failed", 500)
			}))
			defer srv.Close()

			s := Service{Transfers: store, Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/"}
			if op == "docs.insert" {
				if _, err = s.Insert(context.Background(), a, InsertInput{DocumentID: "doc", UploadID: m.ID, PlanOnly: true}); err != nil {
					t.Fatal(err)
				}

				f, _, openErr := store.OpenUpload(t.Context(), m.ID, a, op)
				if openErr != nil {
					t.Fatal("plan consumed upload", openErr)
				}

				f.Close()
				store.FinishUpload(t.Context(), m.ID, a, false, true)

				if posts != 0 {
					t.Fatal(posts)
				}
			} else {
				kind := "header"
				if op == "docs.footer.create" {
					kind = "footer"
				}

				if op == "docs.insert-footnote" {
					kind = "footnote"
				}

				_, err = s.createSegment(context.Background(), a, SegmentCreateInput{DocumentID: "doc", UploadID: m.ID}, kind)
				if err == nil {
					t.Fatal("missing partial error")
				}

				if f, _, err := store.OpenUpload(t.Context(), m.ID, a, op); err == nil {
					f.Close()
					t.Fatal("partial composite upload claim released")
				}

				if posts != 2 {
					t.Fatal(posts)
				}
			}
		})
	}
}

func TestCompositeSectionSelectionAndTableRejection(t *testing.T) {
	posts := 0

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if r.Method == "GET" {
			w.Write([]byte(`{"documentId":"doc","revisionId":"r1","body":{"content":[{"startIndex":0,"endIndex":1,"sectionBreak":{}},{"startIndex":1,"endIndex":5,"paragraph":{}},{"startIndex":5,"endIndex":6,"sectionBreak":{}},{"startIndex":6,"endIndex":10,"paragraph":{}},{"startIndex":10,"endIndex":20,"table":{}},{"startIndex":20,"endIndex":21,"paragraph":{}}]}}`))
			return
		}

		posts++
		var b api.BatchUpdateDocumentRequest
		json.NewDecoder(r.Body).Decode(&b)

		if b.Requests[0].CreateHeader.SectionBreakLocation.Index != 5 {
			t.Error(b)
		}

		w.Write([]byte(`{"replies":[{"createHeader":{"headerId":"h"}}]}`))
	}))
	defer srv.Close()
	s := Service{Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/"}

	index := int64(7)
	if _, err := s.CreateHeader(context.Background(), core.Access{}, SegmentCreateInput{DocumentID: "doc", InsertPlacement: InsertPlacement{Index: &index}}); err != nil {
		t.Fatal(err)
	}

	index = 12
	if _, err := s.CreateHeader(context.Background(), core.Access{}, SegmentCreateInput{DocumentID: "doc", InsertPlacement: InsertPlacement{Index: &index}}); err == nil {
		t.Fatal("table section accepted")
	}

	if posts != 1 {
		t.Fatal(posts)
	}
}
