package docs

import (
	"bytes"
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
	"unicode/utf16"

	api "google.golang.org/api/docs/v1"

	"github.com/carlos-sarmiento/googs/internal/core"
)

func paragraph(index int64, text string) *api.StructuralElement {
	end := index + int64(len(utf16.Encode([]rune(text))))
	return &api.StructuralElement{StartIndex: index, EndIndex: end, Paragraph: &api.Paragraph{Elements: []*api.ParagraphElement{{StartIndex: index, EndIndex: end, TextRun: &api.TextRun{Content: text}}}}}
}

func TestMarkdownTableAndImageMultiPassRevisions(t *testing.T) {
	for _, failStage := range []int{-1, 2, 3} {
		t.Run(fmt.Sprint(failStage), func(t *testing.T) {
			phase := 0
			var inserted string
			var tableIndex int64
			cells := []string{"", ""}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.Method == "GET" {
					var body []*api.StructuralElement
					if phase == 0 {
						body = []*api.StructuralElement{paragraph(1, "old\n")}
					} else if phase == 1 {
						body = []*api.StructuralElement{paragraph(1, inserted+"\n")}
					} else {
						c1 := tableIndex + 4
						c2 := c1 + 3 + int64(len(utf16.Encode([]rune(cells[0]))))
						body = []*api.StructuralElement{{StartIndex: tableIndex + 1, EndIndex: c2 + int64(len(utf16.Encode([]rune(cells[1])))) + 5, Table: &api.Table{Rows: 1, Columns: 2, TableRows: []*api.TableRow{{TableCells: []*api.TableCell{{Content: []*api.StructuralElement{paragraph(c1, cells[0]+"\n")}}, {Content: []*api.StructuralElement{paragraph(c2, cells[1]+"\n")}}}}}}}}
					}
					json.NewEncoder(w).Encode(&api.Document{DocumentId: "doc", RevisionId: fmt.Sprintf("r%d", phase), Tabs: []*api.Tab{{TabProperties: &api.TabProperties{TabId: "tab", Title: "Tab"}, DocumentTab: &api.DocumentTab{Body: &api.Body{Content: body}}}}})
					return
				}
				var batch api.BatchUpdateDocumentRequest
				if e := json.NewDecoder(r.Body).Decode(&batch); e != nil {
					t.Fatal(e)
				}
				if batch.WriteControl == nil || batch.WriteControl.RequiredRevisionId != fmt.Sprintf("r%d", phase) {
					t.Errorf("phase %d revision=%+v", phase, batch.WriteControl)
				}
				if phase == failStage {
					w.WriteHeader(503)
					w.Write([]byte(`{"error":{"message":"uncertain"}}`))
					return
				}
				switch phase {
				case 0:
					if batch.Requests[0].DeleteContentRange == nil {
						t.Error("replace did not delete")
					}
					for _, q := range batch.Requests {
						if q.InsertText != nil {
							inserted = q.InsertText.Text
						}
					}
					if !strings.Contains(inserted, "TABLE0") {
						t.Error("missing table placeholder")
					}
				case 1:
					if len(batch.Requests) != 2 || batch.Requests[1].InsertTable == nil {
						t.Fatalf("table phase %+v", batch)
					}
					tableIndex = batch.Requests[1].InsertTable.Location.Index
				case 2:
					var positions []int64
					for _, q := range batch.Requests {
						if q.InsertText != nil {
							positions = append(positions, q.InsertText.Location.Index)
							if strings.Contains(q.InsertText.Text, "IMAGE0") {
								cells[1] = q.InsertText.Text
							} else {
								cells[0] = q.InsertText.Text
							}
						}
					}
					if len(positions) != 2 || positions[0] <= positions[1] {
						t.Error("cells not populated descending", positions)
					}
				case 3:
					if len(batch.Requests) != 2 || batch.Requests[1].InsertInlineImage == nil {
						t.Fatalf("image phase %+v", batch)
					}
					image := batch.Requests[1].InsertInlineImage
					if image.Uri != "https://example.com/photo.png" || image.ObjectSize.Width.Magnitude != 120 || image.Location.TabId != "tab" {
						t.Fatalf("image=%+v", image)
					}
				default:
					t.Fatalf("unexpected phase %d", phase)
				}
				phase++
				json.NewEncoder(w).Encode(&api.BatchUpdateDocumentResponse{DocumentId: "doc", WriteControl: &api.WriteControl{RequiredRevisionId: fmt.Sprintf("r%d", phase)}})
			}))
			defer srv.Close()
			s := Service{Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/"}
			_, err := s.Write(context.Background(), core.Access{}, WriteInput{DocumentID: "doc", Tab: "tab", Text: "| H😀 | ![photo](https://example.com/photo.png){width=120} |\n|---|---|", Markdown: true, Replace: true})
			if failStage < 0 {
				if err != nil || phase != 4 {
					t.Fatalf("phase=%d error=%v", phase, err)
				}
			} else {
				if err == nil {
					t.Fatal("partial failure hidden")
				}
				var before *core.BeforeEffectError
				if errors.As(err, &before) {
					t.Fatal("partial mutation marked pre-effect", err)
				}
				if !strings.Contains(err.Error(), "do not repeat") {
					t.Fatal("missing recovery guidance", err)
				}
			}
		})
	}
}

func TestRichWritePreflightsInvalidImageAndTableContent(t *testing.T) {
	for _, text := range []string{"![x](file:///tmp/x)", "![x](https://example.com/x){width=-1}", "![x](https://example.com/x){width=NaN}"} {
		if _, e := prepareRich(text); e == nil {
			t.Fatalf("invalid input accepted: %s", text)
		}
	}
}

func TestStagedMarkdownImageLifecycleAndSplitRuns(t *testing.T) {
	for _, failure := range []string{"", "provider", "revision"} {
		t.Run(failure, func(t *testing.T) {
			store, a := transferStore(t)
			data := []byte("image-fixture")
			sum := sha256.Sum256(data)
			m, e := store.PrepareUpload(a, "docs.write", "docs", "image.png", "image/png", int64(len(data)), hex.EncodeToString(sum[:]))
			if e != nil {
				t.Fatal(e)
			}
			_, e = store.Receive(context.Background(), m.ID, nil, bytes.NewReader(data), func([32]byte) (core.Access, error) { return a, nil })
			if e != nil {
				t.Fatal(e)
			}
			phase := 0
			var text, token string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.Method == "GET" {
					content := []*api.StructuralElement{paragraph(1, "\n")}
					revision := "r0"
					if phase > 0 {
						revision = "r1"
						if failure == "revision" {
							revision = "concurrent"
						}
						el := paragraph(1, text+"\n")
						cut := len([]rune(text)) / 2
						left := string([]rune(text)[:cut])
						right := string([]rune(text)[cut:]) + "\n"
						mid := 1 + int64(len(utf16.Encode([]rune(left))))
						el.Paragraph.Elements = []*api.ParagraphElement{{StartIndex: 1, EndIndex: mid, TextRun: &api.TextRun{Content: left}}, {StartIndex: mid, EndIndex: el.EndIndex, TextRun: &api.TextRun{Content: right}}}
						content = []*api.StructuralElement{el}
					}
					json.NewEncoder(w).Encode(&api.Document{DocumentId: "doc", RevisionId: revision, Body: &api.Body{Content: content}})
					return
				}
				var batch api.BatchUpdateDocumentRequest
				json.NewDecoder(r.Body).Decode(&batch)
				if phase == 0 {
					for _, q := range batch.Requests {
						if q.InsertText != nil {
							text = q.InsertText.Text
						}
					}
					phase++
					json.NewEncoder(w).Encode(&api.BatchUpdateDocumentResponse{WriteControl: &api.WriteControl{RequiredRevisionId: "r1"}})
					return
				}
				if batch.WriteControl.RequiredRevisionId != "r1" {
					t.Error("image revision guard missing")
				}
				img := batch.Requests[1].InsertInlineImage
				if img == nil {
					t.Fatal("image request missing")
				}
				token = img.Uri[strings.LastIndex(img.Uri, "/")+1:]
				f, meta, e := store.OpenProvider(token)
				if e != nil {
					t.Fatal(e)
				}
				got, _ := io.ReadAll(f)
				f.Close()
				if !bytes.Equal(got, data) || meta.ID != m.ID {
					t.Fatal("wrong provider bytes")
				}
				if img.Location.Index != 4 {
					t.Fatalf("UTF16 offset=%d", img.Location.Index)
				}
				if failure == "provider" {
					w.WriteHeader(503)
					w.Write([]byte(`{"error":{"message":"uncertain"}}`))
					return
				}
				phase++
				json.NewEncoder(w).Encode(&api.BatchUpdateDocumentResponse{WriteControl: &api.WriteControl{RequiredRevisionId: "r2"}})
			}))
			defer srv.Close()
			s := Service{Accounts: provider{srv.Client()}, Transfers: store, Endpoint: srv.URL + "/"}
			_, e = s.Write(context.Background(), a, WriteInput{DocumentID: "doc", Markdown: true, Text: "😀 ![photo](upload:" + m.ID + ")"})
			if (e != nil) != (failure != "") {
				t.Fatalf("error=%v", e)
			}
			status, _ := store.Status(m.ID, a)
			want := "consumed"
			if failure != "" {
				want = "claimed"
			}
			if status.Status != want {
				t.Fatalf("status=%s want=%s", status.Status, want)
			}
			if token != "" {
				if _, _, e = store.OpenProvider(token); e == nil {
					t.Fatal("provider URL survived completion")
				}
			}
			if failure == "revision" && phase != 1 {
				t.Fatal("continued after concurrent edit")
			}
		})
	}
}

func TestTableCellLiteralSeparatorAndNestedListFormatting(t *testing.T) {
	requests, e := richCellRequests("---", 5, "tab", false)
	if e != nil || len(requests) != 1 || requests[0].InsertText.Text != "---" {
		t.Fatalf("literal separator changed: %+v %v", requests, e)
	}
	requests, e = richCellRequests("- one\n  - 😀 two", 5, "tab", true)
	if e != nil {
		t.Fatal(e)
	}
	bullet := false
	for _, r := range requests {
		if r.CreateParagraphBullets != nil {
			bullet = true
			if r.CreateParagraphBullets.Range.TabId != "tab" {
				t.Fatal("bullet lost selected tab")
			}
		}
	}
	if !bullet {
		t.Fatal("nested list became plain text")
	}
}

func TestFindReplaceMarkdownTableAndImageMultiPassRevisions(t *testing.T) {
	for _, failStage := range []int{-1, 2, 3} {
		t.Run(fmt.Sprint(failStage), func(t *testing.T) {
			phase := 0
			var inserted string
			var tableIndex int64
			cells := []string{"", ""}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.Method == "GET" {
					var body []*api.StructuralElement
					if phase == 0 {
						body = []*api.StructuralElement{paragraph(1, "old\n")}
					} else if phase == 1 {
						body = []*api.StructuralElement{paragraph(1, inserted+"\n")}
					} else {
						c1 := tableIndex + 4
						c2 := c1 + 3 + int64(len(utf16.Encode([]rune(cells[0]))))
						body = []*api.StructuralElement{{StartIndex: tableIndex + 1, EndIndex: c2 + int64(len(utf16.Encode([]rune(cells[1])))) + 5, Table: &api.Table{Rows: 1, Columns: 2, TableRows: []*api.TableRow{{TableCells: []*api.TableCell{{Content: []*api.StructuralElement{paragraph(c1, cells[0]+"\n")}}, {Content: []*api.StructuralElement{paragraph(c2, cells[1]+"\n")}}}}}}}}
					}
					json.NewEncoder(w).Encode(&api.Document{DocumentId: "doc", RevisionId: fmt.Sprintf("r%d", phase), Tabs: []*api.Tab{{TabProperties: &api.TabProperties{TabId: "tab", Title: "Tab"}, DocumentTab: &api.DocumentTab{Body: &api.Body{Content: body}}}}})
					return
				}
				var batch api.BatchUpdateDocumentRequest
				if e := json.NewDecoder(r.Body).Decode(&batch); e != nil {
					t.Fatal(e)
				}
				if batch.WriteControl == nil || batch.WriteControl.RequiredRevisionId != fmt.Sprintf("r%d", phase) {
					t.Errorf("phase %d revision=%+v", phase, batch.WriteControl)
				}
				if phase == failStage {
					w.WriteHeader(503)
					w.Write([]byte(`{"error":{"message":"uncertain"}}`))
					return
				}
				switch phase {
				case 0:
					if batch.Requests[0].DeleteContentRange == nil {
						t.Error("replace did not delete")
					}
					for _, q := range batch.Requests {
						if q.InsertText != nil {
							inserted = q.InsertText.Text
						}
					}
					if !strings.Contains(inserted, "TABLE0") {
						t.Error("missing table placeholder")
					}
				case 1:
					if len(batch.Requests) != 2 || batch.Requests[1].InsertTable == nil {
						t.Fatalf("table phase %+v", batch)
					}
					tableIndex = batch.Requests[1].InsertTable.Location.Index
				case 2:
					var positions []int64
					for _, q := range batch.Requests {
						if q.InsertText != nil {
							positions = append(positions, q.InsertText.Location.Index)
							if strings.Contains(q.InsertText.Text, "IMAGE0") {
								cells[1] = q.InsertText.Text
							} else {
								cells[0] = q.InsertText.Text
							}
						}
					}
					if len(positions) != 2 || positions[0] <= positions[1] {
						t.Error("cells not populated descending", positions)
					}
				case 3:
					if len(batch.Requests) != 2 || batch.Requests[1].InsertInlineImage == nil {
						t.Fatalf("image phase %+v", batch)
					}
					image := batch.Requests[1].InsertInlineImage
					if image.Uri != "https://example.com/photo.png" || image.ObjectSize.Width.Magnitude != 120 || image.Location.TabId != "tab" {
						t.Fatalf("image=%+v", image)
					}
				default:
					t.Fatalf("unexpected phase %d", phase)
				}
				phase++
				json.NewEncoder(w).Encode(&api.BatchUpdateDocumentResponse{DocumentId: "doc", WriteControl: &api.WriteControl{RequiredRevisionId: fmt.Sprintf("r%d", phase)}})
			}))
			defer srv.Close()
			s := Service{Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/"}
			_, err := s.Replace(context.Background(), core.Access{}, ReplaceInput{DocumentID: "doc", Tab: "tab", Find: "old", Replace: "| H😀 | ![photo](https://example.com/photo.png){width=120} |\n|---|---|", Format: "markdown"})
			if failStage < 0 {
				if err != nil || phase != 4 {
					t.Fatalf("phase=%d error=%v", phase, err)
				}
			} else {
				if err == nil {
					t.Fatal("partial failure hidden")
				}
				var before *core.BeforeEffectError
				if errors.As(err, &before) {
					t.Fatal("partial mutation marked pre-effect", err)
				}
				if !strings.Contains(err.Error(), "do not repeat") {
					t.Fatal("missing recovery guidance", err)
				}
			}
		})
	}
}
