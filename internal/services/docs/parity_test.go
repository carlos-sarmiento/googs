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
	"time"

	api "google.golang.org/api/docs/v1"
	"google.golang.org/api/drive/v3"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
	"github.com/carlos-sarmiento/googs/internal/transfers"
)

func transferStore(t *testing.T) (*transfers.Store, core.Access) {
	t.Helper()

	store, e := transfers.Open(t.TempDir(), "https://googs.example", transfers.DefaultLimits())
	if e != nil {
		t.Fatal(e)
	}

	t.Cleanup(func() { store.Close() })

	return store, core.Access{Principal: core.Principal{AgentID: "agent", SessionFingerprint: "session"}, Account: core.Account{Subject: "123"}, ExpiresAt: time.Now().Add(time.Hour)}
}

func stageText(t *testing.T, s *transfers.Store, a core.Access, text string) string {
	t.Helper()
	sum := sha256.Sum256([]byte(text))

	m, e := s.PrepareUpload(t.Context(), a, "docs.write", "docs", "text.md", "text/plain", int64(len(text)), hex.EncodeToString(sum[:]))
	if e != nil {
		t.Fatal(e)
	}

	_, e = s.Receive(context.Background(), m.ID, nil, strings.NewReader(text), func([32]byte) (core.Access, error) { return a, nil })
	if e != nil {
		t.Fatal(e)
	}

	return m.ID
}

func TestStagedTextWriteLifecycle(t *testing.T) {
	for _, tc := range []struct {
		name, text string
		status     int
		wantStatus string
		wantError  bool
	}{{"success", "# Heading", 200, "consumed", false}, {"invalid UTF8", string([]byte{255}), 200, "ready", true}, {"ambiguous provider error", "text", 503, "claimed", true}, {"unsupported markdown", "![image](file:///tmp/a)", 200, "ready", true}} {
		t.Run(tc.name, func(t *testing.T) {
			store, a := transferStore(t)
			id := stageText(t, store, a, tc.text)
			var batch api.BatchUpdateDocumentRequest
			mutations := 0

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")

				if r.Method == "GET" {
					w.Write([]byte(documentFixture))
					return
				}

				mutations++

				json.NewDecoder(r.Body).Decode(&batch)
				w.WriteHeader(tc.status)
				w.Write([]byte(`{"documentId":"doc"}`))
			}))
			defer srv.Close()
			s := Service{Transfers: store, Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/"}

			_, e := s.Write(context.Background(), a, WriteInput{DocumentID: "doc", UploadID: id, Markdown: true})
			if (e != nil) != tc.wantError {
				t.Fatalf("error=%v", e)
			}

			m, e := store.Status(t.Context(), id, a)
			if e != nil || m.Status != tc.wantStatus {
				t.Fatalf("status=%s error=%v", m.Status, e)
			}

			if tc.wantStatus == "ready" && mutations != 0 {
				t.Fatal("invalid content mutated provider")
			}

			if !tc.wantError && (len(batch.Requests) < 2 || batch.Requests[0].InsertText.Text != "Heading\n") {
				t.Fatalf("staged markdown not rendered: %+v", batch.Requests)
			}
		})
	}
}

func TestCreateParentAndPageless(t *testing.T) {
	var file drive.File
	var batch api.BatchUpdateDocumentRequest

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if strings.HasSuffix(r.URL.Path, ":batchUpdate") {
			json.NewDecoder(r.Body).Decode(&batch)
			w.Write([]byte(`{}`))

			return
		}

		if r.URL.Query().Get("supportsAllDrives") != "true" {
			t.Error("shared drives missing")
		}

		json.NewDecoder(r.Body).Decode(&file)
		w.Write([]byte(`{"id":"newdoc","name":"Title"}`))
	}))
	defer srv.Close()
	s := Service{Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/", DriveEndpoint: srv.URL + "/"}

	doc, e := s.Create(context.Background(), core.Access{}, CreateInput{Title: "Title", Parent: "folder", Pageless: true})
	if e != nil {
		t.Fatal(e)
	}

	if doc.DocumentId != "newdoc" || file.MimeType != "application/vnd.google-apps.document" || len(file.Parents) != 1 || file.Parents[0] != "folder" {
		t.Fatalf("doc=%+v file=%+v", doc, file)
	}

	if len(batch.Requests) != 1 || batch.Requests[0].UpdateDocumentStyle.DocumentStyle.DocumentFormat.DocumentMode != "PAGELESS" {
		t.Fatal("pageless missing")
	}
}

func TestTabExportTransfersOnlySelectedTab(t *testing.T) {
	store, a := transferStore(t)
	body := []byte("# nested export\n")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/export") {
			if r.URL.Path != "/document/d/doc/export" || r.URL.Query().Get("tab") != "child" || r.URL.Query().Get("format") != "markdown" {
				t.Error(r.URL)
			}

			w.Write(body)

			return
		}

		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(documentFixture))
	}))
	defer srv.Close()
	s := Service{Transfers: store, Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/", TabExportBaseURL: srv.URL}

	m, e := s.Export(context.Background(), a, ExportInput{DocumentID: "doc", Tab: "Nested", Format: "md"})
	if e != nil {
		t.Fatal(e)
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		m, e = store.Status(t.Context(), m.ID, a)
		if e != nil {
			t.Fatal(e)
		}

		if m.Status == "ready" {
			break
		}

		if m.Status == "failed" {
			t.Fatalf("export failed: %+v", m)
		}

		time.Sleep(5 * time.Millisecond)
	}

	f, _, e := store.OpenDownload(t.Context(), m.ID, a)
	if e != nil {
		t.Fatal(e)
	}
	defer f.Close()

	got, e := io.ReadAll(f)
	if e != nil || !bytes.Equal(got, body) {
		t.Fatalf("body=%q error=%v", got, e)
	}
}

func TestAddressedSedUsesSelectedTabAndPreservesTerminalNewline(t *testing.T) {
	for _, tc := range []struct {
		expression string
		index, end int64
		text       string
	}{{"1d", 1, 4, ""}, {"$a/tail/", 4, 0, "\ntail"}, {"1i/head/", 1, 0, "head\n"}} {
		t.Run(tc.expression, func(t *testing.T) {
			var batch api.BatchUpdateDocumentRequest

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")

				if r.Method == "GET" {
					w.Write([]byte(documentFixture))
					return
				}

				json.NewDecoder(r.Body).Decode(&batch)
				w.Write([]byte(`{}`))
			}))
			defer srv.Close()
			s := Service{Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/"}

			in := SedInput{DocumentID: "doc", Tab: "Second", Expression: tc.expression}
			if e := in.Validate(); e != nil {
				t.Fatal(e)
			}

			_, e := s.Sed(context.Background(), core.Access{}, in)
			if e != nil {
				t.Fatal(e)
			}

			if len(batch.Requests) != 1 || batch.WriteControl.RequiredRevisionId != "revision-1" {
				t.Fatalf("requests=%+v", batch)
			}

			if tc.text == "" {
				r := batch.Requests[0].DeleteContentRange.Range
				if r.StartIndex != tc.index || r.EndIndex != tc.end || r.TabId != "second" {
					t.Fatal(r)
				}
			} else {
				r := batch.Requests[0].InsertText
				if r.Text != tc.text || r.Location.Index != tc.index || r.Location.TabId != "second" {
					t.Fatal(r)
				}
			}
		})
	}
}

func TestStagedUpdateAndCellInputs(t *testing.T) {
	for _, operation := range []string{"docs.update", "docs.cell-update"} {
		t.Run(operation, func(t *testing.T) {
			store, a := transferStore(t)
			text := "staged 😀 text"
			sum := sha256.Sum256([]byte(text))

			m, e := store.PrepareUpload(t.Context(), a, operation, "docs", "input.txt", "text/plain", int64(len(text)), hex.EncodeToString(sum[:]))
			if e != nil {
				t.Fatal(e)
			}

			_, e = store.Receive(context.Background(), m.ID, nil, strings.NewReader(text), func([32]byte) (core.Access, error) { return a, nil })
			if e != nil {
				t.Fatal(e)
			}
			var batch api.BatchUpdateDocumentRequest

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")

				if r.Method == "GET" {
					if operation == "docs.update" {
						w.Write([]byte(documentFixture))
					} else {
						w.Write([]byte(`{"documentId":"doc","revisionId":"revision-1","body":{"content":[{"startIndex":1,"endIndex":15,"table":{"rows":1,"columns":1,"tableRows":[{"tableCells":[{"startIndex":3,"endIndex":14,"content":[{"startIndex":4,"endIndex":8,"paragraph":{"elements":[{"startIndex":4,"endIndex":8,"textRun":{"content":"old\n"}}]}}]}]}]}},{"startIndex":15,"endIndex":16,"paragraph":{"elements":[{"startIndex":15,"endIndex":16,"textRun":{"content":"\n"}}]}}]}}`))
					}

					return
				}

				json.NewDecoder(r.Body).Decode(&batch)
				w.Write([]byte(`{}`))
			}))
			defer srv.Close()

			s := Service{Transfers: store, Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/"}
			if operation == "docs.update" {
				_, e = s.Update(context.Background(), a, UpdateInput{DocumentID: "doc", UploadID: m.ID})
			} else {
				_, e = s.Cell(context.Background(), a, CellInput{DocumentID: "doc", UploadID: m.ID, Row: 1, Col: 1, Format: "plain"})
			}

			if e != nil {
				t.Fatal(e)
			}
			found := false

			for _, r := range batch.Requests {
				if r.InsertText != nil && r.InsertText.Text == text {
					found = true
				}
			}

			status, e := store.Status(t.Context(), m.ID, a)
			if e != nil || status.Status != "consumed" || !found {
				t.Fatalf("status=%+v batch=%+v err=%v", status, batch, e)
			}
		})
	}
}

func TestReviewedDocsReadPolicies(t *testing.T) {
	r := registry.New()
	if e := (&Service{}).Register(r); e != nil {
		t.Fatal(e)
	}

	for _, name := range []string{"docs_export", "docs_list_tabs", "docs_paragraphs_list"} {
		tool, ok := r.Get(name)
		if !ok || tool.Effect != "read" || tool.MutatesProvider {
			t.Fatalf("unsafe read descriptor %s", name)
		}
	}

	for _, name := range []string{"docs_write", "docs_update", "docs_cell_update"} {
		tool, ok := r.Get(name)
		if !ok || !tool.AcceptsUpload {
			t.Fatalf("missing upload contract %s", name)
		}
	}

	sed, _ := r.Get("docs_sed")
	if sed.Effect != "destructive" {
		t.Fatal("structural sed needs destructive grant")
	}
}

func TestTabListingAndParagraphStyleFilter(t *testing.T) {
	fixture := strings.Replace(documentFixture, `"paragraph":{"elements"`, `"paragraph":{"paragraphStyle":{"namedStyleType":"HEADING_2"},"elements"`, 1)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(fixture))
	}))
	defer srv.Close()
	s := Service{Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/"}

	tabs, e := s.Tabs(context.Background(), core.Access{}, GetInput{DocumentID: "doc"})
	if e != nil {
		t.Fatal(e)
	}

	if len(tabs.Tabs) != 3 || tabs.Tabs[2].ID != "child" || tabs.Tabs[2].ParentID != "second" {
		t.Fatalf("tabs=%+v", tabs)
	}

	out, e := s.inspect(context.Background(), core.Access{}, InspectInput{GetInput: GetInput{DocumentID: "doc", AllTabs: true}, Style: "HEADING_2"}, "paragraphs.list")
	if e != nil || len(out.Items) != 1 {
		t.Fatalf("filtered=%+v error=%v", out, e)
	}
}

func TestWholeDocumentExportUsesDriveAndOwnedTransfer(t *testing.T) {
	store, a := transferStore(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || !strings.HasSuffix(r.URL.Path, "/files/doc/export") || r.URL.Query().Get("mimeType") != "application/pdf" {
			t.Error(r.URL)
		}

		w.Write([]byte("%PDF-fixture"))
	}))
	defer srv.Close()
	s := Service{Transfers: store, Accounts: provider{srv.Client()}, DriveEndpoint: srv.URL + "/"}

	m, e := s.Export(context.Background(), a, ExportInput{DocumentID: "doc"})
	if e != nil {
		t.Fatal(e)
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		m, e = store.Status(t.Context(), m.ID, a)
		if e != nil {
			t.Fatal(e)
		}

		if m.Status == "ready" {
			break
		}

		time.Sleep(5 * time.Millisecond)
	}
	wrong := a

	wrong.Account.Subject = "other"
	if _, _, e = store.OpenDownload(t.Context(), m.ID, wrong); e == nil {
		t.Fatal("cross-account export permitted")
	}

	f, _, e := store.OpenDownload(t.Context(), m.ID, a)
	if e != nil {
		t.Fatal(e)
	}
	defer f.Close()

	data, e := io.ReadAll(f)
	if e != nil || string(data) != "%PDF-fixture" {
		t.Fatalf("data=%q error=%v", data, e)
	}
}

func TestCellStyleRangesStayInsideInsertedUTF16Text(t *testing.T) {
	requests := []*api.Request{{UpdateTextStyle: &api.UpdateTextStyleRequest{Range: &api.Range{StartIndex: 4, EndIndex: 9}}}, {CreateParagraphBullets: &api.CreateParagraphBulletsRequest{Range: &api.Range{StartIndex: 7, EndIndex: 9}}}}

	got := clampCellStyles(requests, 7)
	if len(got) != 1 || got[0].UpdateTextStyle.Range.EndIndex != 7 {
		t.Fatalf("escaped cell styles: %+v", got)
	}
}

func TestCreateStagedMarkdownLifecycle(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprint(fail), func(t *testing.T) {
			store, a := transferStore(t)
			text := "# Imported\n\n**bold**"
			sum := sha256.Sum256([]byte(text))

			m, e := store.PrepareUpload(t.Context(), a, "docs.create", "docs", "doc.md", "text/markdown", int64(len(text)), hex.EncodeToString(sum[:]))
			if e != nil {
				t.Fatal(e)
			}

			_, e = store.Receive(context.Background(), m.ID, nil, strings.NewReader(text), func([32]byte) (core.Access, error) { return a, nil })
			if e != nil {
				t.Fatal(e)
			}
			creates, writes := 0, 0

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")

				if r.Method == "GET" {
					w.Write([]byte(`{"documentId":"new","revisionId":"r1","body":{"content":[{"startIndex":1,"endIndex":2,"paragraph":{"elements":[{"startIndex":1,"endIndex":2,"textRun":{"content":"\n"}}]}}]}}`))
					return
				}

				if strings.HasSuffix(r.URL.Path, ":batchUpdate") {
					writes++
					var batch api.BatchUpdateDocumentRequest
					json.NewDecoder(r.Body).Decode(&batch)

					if batch.WriteControl.RequiredRevisionId != "r1" || !strings.Contains(batch.Requests[0].InsertText.Text, "Imported") {
						t.Fatal("Markdown import missing", batch)
					}

					if fail {
						w.WriteHeader(503)
						w.Write([]byte(`{"error":{"message":"uncertain"}}`))

						return
					}

					w.Write([]byte(`{"documentId":"new"}`))

					return
				}

				creates++

				w.Write([]byte(`{"documentId":"new","title":"Imported"}`))
			}))
			defer srv.Close()
			s := Service{Accounts: provider{srv.Client()}, Transfers: store, Endpoint: srv.URL + "/"}

			doc, e := s.Create(context.Background(), a, CreateInput{Title: "Imported", UploadID: m.ID})
			if doc == nil || doc.DocumentId != "new" || (e != nil) != fail || creates != 1 || writes != 1 {
				t.Fatalf("doc=%+v error=%v calls=%d/%d", doc, e, creates, writes)
			}

			if fail {
				var before *core.BeforeEffectError
				if errors.As(e, &before) {
					t.Fatal("created document labeled no effect")
				}
			}
			status, _ := store.Status(t.Context(), m.ID, a)

			want := "consumed"
			if fail {
				want = "claimed"
			}

			if status.Status != want {
				t.Fatal(status.Status, want)
			}
		})
	}
}
