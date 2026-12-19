package docs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	api "google.golang.org/api/docs/v1"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/docssed"
)

func invokeSedComposite(t *testing.T, s *Service, a core.Access, expression string) (int, bool, error) {
	t.Helper()

	program, e := docssed.Parse(expression)
	if e != nil {
		t.Fatal(e)
	}

	program, e = docssed.Enrich(program)
	if e != nil {
		t.Fatal(e)
	}

	l, e := s.loadEdit(context.Background(), a, "doc", "t")
	if e != nil {
		t.Fatal(e)
	}

	return s.sedComposite(context.Background(), a, SedInput{DocumentID: "doc", Tab: "t"}, l, program.Expressions[0])
}

func sedFixture(revision string, body []*api.StructuralElement) *api.Document {
	return &api.Document{DocumentId: "doc", RevisionId: revision, Tabs: []*api.Tab{{TabProperties: &api.TabProperties{TabId: "t"}, DocumentTab: &api.DocumentTab{Body: &api.Body{Content: body}}}}}
}

func TestSedCompositeTablePopulationExactIndicesAndHeaders(t *testing.T) {
	for _, mode := range []string{"cells", "header", "concurrent", "failure", "wrong_table"} {
		t.Run(mode, func(t *testing.T) {
			posts := 0

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")

				if r.Method == "GET" {
					doc := sedFixture("r1", []*api.StructuralElement{paragraph(1, "placeholder placeholder\n")}) //nolint:dupword // repeated word is the fixture under test
					if posts > 0 {
						doc.RevisionId = "r2"
						if mode == "concurrent" {
							doc.RevisionId = "other"
						}

						start := int64(2)
						if mode == "wrong_table" {
							start = 3
						}
						doc.Tabs[0].DocumentTab.Body.Content = []*api.StructuralElement{{StartIndex: start, EndIndex: 12, Table: &api.Table{Rows: 1, Columns: 2, TableRows: []*api.TableRow{{TableCells: []*api.TableCell{{Content: []*api.StructuralElement{paragraph(4, "\n")}}, {Content: []*api.StructuralElement{paragraph(8, "\n")}}}}}}}, paragraph(12, "\n")}
					}

					json.NewEncoder(w).Encode(doc)

					return
				}

				posts++
				var b api.BatchUpdateDocumentRequest
				json.NewDecoder(r.Body).Decode(&b)

				if posts == 1 {
					if b.WriteControl.RequiredRevisionId != "r1" || len(b.Requests) != 2 || b.Requests[0].DeleteContentRange.Range.EndIndex != 12 || b.Requests[1].InsertTable.Location.TabId != "t" {
						t.Error(b)
					}

					w.Write([]byte(`{"writeControl":{"requiredRevisionId":"r2"}}`))

					return
				}

				if b.WriteControl.RequiredRevisionId != "r2" {
					t.Error(b)
				}

				if mode == "header" {
					if len(b.Requests) != 1 || b.Requests[0].PinTableHeaderRows.TableStartLocation.Index != 2 || b.Requests[0].PinTableHeaderRows.PinnedHeaderRowsCount != 1 {
						t.Error(b)
					}
				} else {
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

					if len(indices) != 2 || indices[0] != 8 || indices[1] != 4 || !bold {
						t.Error(indices, bold)
					}
				}

				if mode == "failure" {
					http.Error(w, "uncertain", 500)
					return
				}

				w.Write([]byte(`{}`))
			}))
			defer srv.Close()
			s := Service{Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/"}

			expression := `s@placeholder@| **Bold** | B |\n|---|---|@g`
			if mode == "header" {
				expression = `s@placeholder@|1x2:header|@`
			}

			count, handled, err := invokeSedComposite(t, &s, core.Access{}, expression)
			if !handled {
				t.Fatal("not handled")
			}

			if mode == "cells" || mode == "header" {
				if err != nil || count != 1 || posts != 2 {
					t.Fatal(count, posts, err)
				}
			} else {
				var before *core.BeforeEffectError
				if err == nil || errors.As(err, &before) {
					t.Fatal("partial effect missing", err)
				}

				if (mode == "concurrent" || mode == "wrong_table") && posts != 1 {
					t.Fatal(posts)
				}
			}
		})
	}
}

func TestSedCompositeFootnotesReverseOrderAndPartialFailure(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprint(fail), func(t *testing.T) {
			posts := 0

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")

				if r.Method == "GET" {
					json.NewEncoder(w).Encode(sedFixture("r0", []*api.StructuralElement{paragraph(1, "note note\n")})) //nolint:dupword // repeated word is the fixture under test
					return
				}
				var b api.BatchUpdateDocumentRequest
				json.NewDecoder(r.Body).Decode(&b)

				if b.WriteControl.RequiredRevisionId != fmt.Sprintf("r%d", posts) {
					t.Error(b.WriteControl)
				}
				phase := posts
				posts++

				if phase%2 == 0 {
					index := int64(6)
					if phase == 2 {
						index = 1
					}

					if len(b.Requests) != 2 || b.Requests[0].DeleteContentRange.Range.StartIndex != index || b.Requests[1].CreateFootnote.Location.Index != index || b.Requests[1].CreateFootnote.Location.TabId != "t" {
						t.Error(b)
					}

					json.NewEncoder(w).Encode(&api.BatchUpdateDocumentResponse{Replies: []*api.Response{{}, {CreateFootnote: &api.CreateFootnoteResponse{FootnoteId: fmt.Sprintf("fn%d", phase)}}}, WriteControl: &api.WriteControl{RequiredRevisionId: fmt.Sprintf("r%d", posts)}})

					return
				}

				q := b.Requests[0].InsertText
				if q.Text != "citation" || q.EndOfSegmentLocation.SegmentId != fmt.Sprintf("fn%d", phase-1) || q.EndOfSegmentLocation.TabId != "t" {
					t.Error(q)
				}

				if fail {
					http.Error(w, "uncertain", 500)
					return
				}

				json.NewEncoder(w).Encode(&api.BatchUpdateDocumentResponse{WriteControl: &api.WriteControl{RequiredRevisionId: fmt.Sprintf("r%d", posts)}})
			}))
			defer srv.Close()
			s := Service{Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/"}

			count, handled, err := invokeSedComposite(t, &s, core.Access{}, `s/note/[^citation]/g`)
			if !handled {
				t.Fatal("not handled")
			}

			if fail {
				var before *core.BeforeEffectError
				if err == nil || errors.As(err, &before) || posts != 2 {
					t.Fatal(err, posts)
				}
			} else if err != nil || count != 2 || posts != 4 {
				t.Fatal(count, posts, err)
			}
		})
	}
}

func TestSedCompositeOwnedImageSeparatedEffectsAndClaims(t *testing.T) {
	for _, mode := range []string{"success", "failure", "missing_revision", "wrong_owner"} {
		t.Run(mode, func(t *testing.T) {
			store, a := transferStore(t)
			data := "image bytes"
			sum := sha256.Sum256([]byte(data))

			operation := "docs.sed"
			if mode == "wrong_owner" {
				operation = "docs.write"
			}

			m, e := store.PrepareUpload(t.Context(), a, operation, "docs", "image.png", "image/png", int64(len(data)), hex.EncodeToString(sum[:]))
			if e != nil {
				t.Fatal(e)
			}

			if _, e = store.Receive(context.Background(), m.ID, nil, strings.NewReader(data), func([32]byte) (core.Access, error) { return a, nil }); e != nil {
				t.Fatal(e)
			}
			posts := 0
			token := ""

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")

				if r.Method == "GET" {
					json.NewEncoder(w).Encode(sedFixture("r1", []*api.StructuralElement{paragraph(1, "😀photo\n")}))
					return
				}

				posts++
				var b api.BatchUpdateDocumentRequest
				json.NewDecoder(r.Body).Decode(&b)

				if posts == 1 {
					if len(b.Requests) != 1 || b.Requests[0].DeleteContentRange.Range.StartIndex != 3 || b.WriteControl.RequiredRevisionId != "r1" {
						t.Error(b)
					}

					if mode == "missing_revision" {
						w.Write([]byte(`{}`))
					} else {
						w.Write([]byte(`{"writeControl":{"requiredRevisionId":"r2"}}`))
					}

					return
				}

				if len(b.Requests) != 1 || b.WriteControl.RequiredRevisionId != "r2" {
					t.Error(b)
				}

				q := b.Requests[0].InsertInlineImage
				if q == nil || q.Location.Index != 3 || q.Location.TabId != "t" || q.ObjectSize == nil || q.ObjectSize.Width == nil || q.ObjectSize.Height == nil || q.ObjectSize.Width.Magnitude != 100 || q.ObjectSize.Height.Magnitude != 50 {
					t.Error(q)
				}
				token = q.Uri[strings.LastIndex(q.Uri, "/")+1:]

				f, _, e := store.OpenProvider(r.Context(), token)
				if e != nil {
					t.Error(e)
					return
				}
				got, _ := io.ReadAll(f)
				f.Close()

				if string(got) != data {
					t.Error(string(got))
				}

				if mode == "failure" {
					http.Error(w, "uncertain", 500)
					return
				}

				w.Write([]byte(`{}`))
			}))
			defer srv.Close()
			s := Service{Transfers: store, Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/"}

			_, handled, err := invokeSedComposite(t, &s, a, `s@photo@![alt](upload:`+m.ID+`){width=100 height=50}@`)
			if !handled {
				t.Fatal("not handled")
			}

			status, _ := store.Status(t.Context(), m.ID, a)

			switch mode {
			case "success":
				if err != nil || posts != 2 || status.Status != "consumed" {
					t.Fatal(err, posts, status)
				}
			case "wrong_owner":
				var before *core.BeforeEffectError
				if !errors.As(err, &before) || posts != 0 || status.Status != "ready" {
					t.Fatal(err, posts, status)
				}
			default:
				var before *core.BeforeEffectError
				if err == nil || errors.As(err, &before) || status.Status != "claimed" {
					t.Fatal(err, status)
				}
			}

			if token != "" {
				if f, _, e := store.OpenProvider(t.Context(), token); e == nil {
					f.Close()
					t.Fatal("fetch grant survived completion")
				}
			}
		})
	}
}

func TestSedCompositeImageReferencesDeleteTextAndPositionedReplacement(t *testing.T) {
	for _, mode := range []string{"delete_all", "last_text", "alt_image", "positioned_image", "no_match"} {
		t.Run(mode, func(t *testing.T) {
			body := []*api.StructuralElement{{StartIndex: 1, EndIndex: 7, Paragraph: &api.Paragraph{Elements: []*api.ParagraphElement{{StartIndex: 1, EndIndex: 2, InlineObjectElement: &api.InlineObjectElement{InlineObjectId: "first"}}, {StartIndex: 2, EndIndex: 4, TextRun: &api.TextRun{Content: "xx"}}, {StartIndex: 4, EndIndex: 5, InlineObjectElement: &api.InlineObjectElement{InlineObjectId: "last"}}, {StartIndex: 5, EndIndex: 7, TextRun: &api.TextRun{Content: "x\n"}}}}}, paragraph(7, "tail\n")}
			doc := sedFixture("r1", body)
			tab := doc.Tabs[0].DocumentTab
			tab.InlineObjects = map[string]api.InlineObject{"first": {InlineObjectProperties: &api.InlineObjectProperties{EmbeddedObject: &api.EmbeddedObject{Title: "Photo One"}}}, "last": {InlineObjectProperties: &api.InlineObjectProperties{EmbeddedObject: &api.EmbeddedObject{Title: "Photo Two"}}}}
			expression := ""

			switch mode {
			case "delete_all":
				expression = `s@!(*)@@g`
			case "last_text":
				expression = `s@!(-1)@caption@`
			case "alt_image":
				expression = `s@![One]@!(https://example.com/new.png)@`
			case "positioned_image":
				body[1].Paragraph.PositionedObjectIds = []string{"floating"}
				tab.PositionedObjects = map[string]api.PositionedObject{"floating": {PositionedObjectProperties: &api.PositionedObjectProperties{EmbeddedObject: &api.EmbeddedObject{Title: "Floating"}}}}
				expression = `s@![Floating]@![new](https://example.com/new.png)@`
			case "no_match":
				expression = `s@![Missing]@@`
			}
			posts := 0

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")

				if r.Method == "GET" {
					json.NewEncoder(w).Encode(doc)
					return
				}

				posts++
				var b api.BatchUpdateDocumentRequest
				json.NewDecoder(r.Body).Decode(&b)

				if b.WriteControl.RequiredRevisionId != "r1" {
					t.Error(b)
				}

				switch mode {
				case "delete_all":
					if len(b.Requests) != 2 || b.Requests[0].DeleteContentRange.Range.StartIndex != 4 || b.Requests[1].DeleteContentRange.Range.StartIndex != 1 || b.Requests[0].DeleteContentRange.Range.TabId != "t" {
						t.Error(b)
					}
				case "last_text":
					if len(b.Requests) != 2 || b.Requests[0].DeleteContentRange.Range.StartIndex != 4 || b.Requests[1].InsertText.Text != "caption" || b.Requests[1].InsertText.Location.Index != 4 {
						t.Error(b)
					}
				case "alt_image", "positioned_image":
					id := "first"
					if mode == "positioned_image" {
						id = "floating"
					}

					if len(b.Requests) != 1 || b.Requests[0].ReplaceImage == nil {
						t.Error(b)
						return
					}

					q := b.Requests[0].ReplaceImage
					if q.ImageObjectId != id || q.TabId != "t" || q.Uri != "https://example.com/new.png" {
						t.Error(q)
					}
				default:
					t.Error("unexpected write")
				}

				w.Write([]byte(`{}`))
			}))
			defer srv.Close()
			s := Service{Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/"}

			count, handled, err := invokeSedComposite(t, &s, core.Access{}, expression)
			if err != nil || !handled {
				t.Fatal(count, handled, err)
			}

			want := 1
			if mode == "delete_all" {
				want = 2
			}

			if mode == "no_match" {
				want = 0
			}

			if count != want || (want == 0 && posts != 0) || (want > 0 && posts != 1) {
				t.Fatal(count, posts)
			}
		})
	}
}

func TestSedCompositePositionalAndAppendFullDispatch(t *testing.T) {
	for _, expression := range []string{`s@$@![new](https://example.com/new.png)@`, `a@hello@![new](https://example.com/new.png)@`, `s@^@|1x2|@`} {
		t.Run(expression, func(t *testing.T) {
			posts := 0

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")

				if r.Method == "GET" {
					json.NewEncoder(w).Encode(sedFixture("r1", []*api.StructuralElement{paragraph(1, "hello\n")}))
					return
				}

				posts++
				var b api.BatchUpdateDocumentRequest
				json.NewDecoder(r.Body).Decode(&b)

				if len(b.Requests) != 1 || b.WriteControl.RequiredRevisionId != "r1" {
					t.Error(b)
					return
				}

				if strings.Contains(expression, "|1x2|") {
					q := b.Requests[0].InsertTable
					if q == nil || q.Location.Index != 1 || q.Columns != 2 {
						t.Error(b)
					}
				} else {
					q := b.Requests[0].InsertInlineImage
					if q == nil || q.Location.Index != 6 || q.Uri != "https://example.com/new.png" {
						t.Error(b)
					}
				}

				w.Write([]byte(`{}`))
			}))
			defer srv.Close()
			s := Service{Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/"}

			result, err := s.Sed(context.Background(), core.Access{}, SedInput{DocumentID: "doc", Tab: "t", Expression: expression})
			if err != nil || result.Replacements != 1 || result.Expressions != 1 || posts != 1 {
				t.Fatal(result, posts, err)
			}
		})
	}
}
