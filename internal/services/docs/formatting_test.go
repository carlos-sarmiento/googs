package docs

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	api "google.golang.org/api/docs/v1"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
)

func TestNativeFormatMatchesUTF16AndPreservesClears(t *testing.T) {
	var batch map[string]json.RawMessage
	posts := 0

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if r.Method == "GET" {
			w.Write([]byte(documentFixture))
			return
		}

		posts++

		json.NewDecoder(r.Body).Decode(&batch)
		w.Write([]byte(`{"documentId":"doc"}`))
	}))
	defer srv.Close()
	s := Service{Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/"}

	reg := registry.New()
	if err := s.Register(reg); err != nil {
		t.Fatal(err)
	}
	op, _ := reg.Get("docs_format")
	args := `{"account":"p","document_id":"doc","tab":"Second","match":"😀X","match_all":true,"match_case":true,"no_bold":true,"no_italic":true,"no_underline":true,"no_strikethrough":true,"no_link":true,"font_family":"Arial","font_size":12,"text_color":"#123","bg_color":"#fff","alignment":"right","line_spacing":150,"heading_level":2,"indent_start":0,"indent_end":0,"indent_first_line":0,"space_above":0,"space_below":0,"keep_with_next":false,"keep_lines_together":false,"spacing_mode":"NEVER_COLLAPSE","no_bullets":true`

	raw := json.RawMessage(args + `,"plan_only":true}`)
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
	if plan.Applied || posts != 0 || plan.RequiredRevisionID != "revision-1" || len(plan.Requests) != 3 {
		t.Fatal(plan, posts)
	}

	if _, err = op.Invoke(context.Background(), core.Access{}, json.RawMessage(args+`,"request_id":"r"}`)); err != nil {
		t.Fatal(err)
	}
	var requests []map[string]json.RawMessage
	json.Unmarshal(batch["requests"], &requests)

	if len(requests) != 3 || posts != 1 {
		t.Fatal(requests, posts)
	}
	var text struct {
		Range api.Range                  `json:"range"`
		Style map[string]json.RawMessage `json:"textStyle"`
	}
	json.Unmarshal(requests[0]["updateTextStyle"], &text)

	if text.Range.StartIndex != 1 || text.Range.EndIndex != 4 || text.Range.TabId != "second" {
		t.Fatal(text.Range)
	}

	for _, key := range []string{"bold", "italic", "underline", "strikethrough"} {
		if string(text.Style[key]) != "false" {
			t.Fatal("clear lost", key, text.Style)
		}
	}
	var para struct {
		Style map[string]json.RawMessage `json:"paragraphStyle"`
	}
	json.Unmarshal(requests[2]["updateParagraphStyle"], &para)

	if string(para.Style["keepWithNext"]) != "false" || string(para.Style["keepLinesTogether"]) != "false" || !strings.Contains(string(para.Style["indentStart"]), `"magnitude":0`) {
		t.Fatal(para.Style)
	}
}

func TestPageLayoutAndWriteFormattingAreAtomic(t *testing.T) {
	var batch api.BatchUpdateDocumentRequest

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if r.Method == "GET" {
			w.Write([]byte(documentFixture))
			return
		}

		json.NewDecoder(r.Body).Decode(&batch)
		w.Write([]byte(`{"documentId":"doc"}`))
	}))
	defer srv.Close()
	s := Service{Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/"}

	reg := registry.New()
	if err := s.Register(reg); err != nil {
		t.Fatal(err)
	}

	layout, _ := reg.Get("docs_page_layout")
	if _, err := layout.Invoke(context.Background(), core.Access{}, json.RawMessage(`{"account":"p","request_id":"r","document_id":"doc","tab":"Second","page_size":"Letter","margin_left":"0","margin_right":"1in","margin_top":"2.54cm","margin_bottom":"25.4mm"}`)); err != nil {
		t.Fatal(err)
	}

	q := batch.Requests[0].UpdateDocumentStyle
	if q.TabId != "second" || q.DocumentStyle.DocumentFormat != nil || q.DocumentStyle.PageSize.Width.Magnitude != 612 || q.DocumentStyle.PageSize.Height.Magnitude != 792 || q.DocumentStyle.MarginLeft.Magnitude != 0 || math.Abs(q.DocumentStyle.MarginRight.Magnitude-72) > 1e-9 || math.Abs(q.DocumentStyle.MarginTop.Magnitude-72) > 1e-9 || math.Abs(q.DocumentStyle.MarginBottom.Magnitude-72) > 1e-9 {
		t.Fatal(q)
	}

	if batch.WriteControl.RequiredRevisionId != "revision-1" {
		t.Fatal(batch.WriteControl)
	}

	plan, err := s.PageLayout(context.Background(), core.Access{}, LayoutInput{DocumentID: "doc", PlanOnly: true})
	if err != nil || plan.Requests[0].UpdateDocumentStyle.DocumentStyle.DocumentFormat.DocumentMode != "PAGELESS" {
		t.Fatal(plan, err)
	}

	write, _ := reg.Get("docs_write")
	if _, err = write.Invoke(context.Background(), core.Access{}, json.RawMessage(`{"account":"p","request_id":"r","document_id":"doc","tab":"Second","text":"new text","replace":true,"bold":true,"bullets":true,"alignment":"center","pageless":true,"page_width":"8in","page_height":"10in"}`)); err != nil {
		t.Fatal(err)
	}

	if len(batch.Requests) != 6 || batch.Requests[0].DeleteContentRange == nil || batch.Requests[1].InsertText == nil || batch.Requests[2].UpdateTextStyle == nil || batch.Requests[3].CreateParagraphBullets == nil || batch.Requests[4].UpdateParagraphStyle == nil || batch.Requests[5].UpdateDocumentStyle == nil {
		t.Fatalf("format composition lost: %+v", batch.Requests)
	}
}

func TestWriteOrphanCheckBlocksBeforeMutation(t *testing.T) {
	writes := 0

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			writes++

			t.Error("orphaning write reached Google")
		}

		w.Header().Set("Content-Type", "application/json")

		if strings.Contains(r.URL.Path, "comments") {
			w.Write([]byte(`{"comments":[{"id":"c1","quotedFileContent":{"value":"😀X"}}]}`))
		} else {
			w.Write([]byte(documentFixture))
		}
	}))
	defer srv.Close()
	s := Service{Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/", DriveEndpoint: srv.URL + "/"}

	_, err := s.Write(context.Background(), core.Access{}, WriteInput{DocumentID: "doc", Tab: "Second", Text: "replacement", Replace: true, Markdown: true, CheckOrphans: true})
	if err == nil || !strings.Contains(err.Error(), "c1") || writes != 0 {
		t.Fatal(err, writes)
	}
}

func TestFormatHeaderAndHeadingLink(t *testing.T) {
	fixture := `{"documentId":"doc","revisionId":"r1","tabs":[{"tabProperties":{"tabId":"tab","title":"T"},"documentTab":{"body":{"content":[{"startIndex":1,"endIndex":7,"paragraph":{"paragraphStyle":{"headingId":"h.real","namedStyleType":"HEADING_1"},"elements":[{"textRun":{"content":"Hello\n"}}]}}]},"headers":{"h":{"content":[{"startIndex":0,"endIndex":7,"paragraph":{"elements":[{"startIndex":0,"endIndex":7,"textRun":{"content":"Header\n"}}]}}]}}}}]}`

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			t.Error("plan mutated")
		}

		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(fixture))
	}))
	defer srv.Close()
	s := Service{Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/"}

	result, err := s.Format(context.Background(), core.Access{}, FormatInput{DocumentID: "doc", Tab: "T", PlanOnly: true, FormatOptions: FormatOptions{Link: "#hello"}})
	if err != nil {
		t.Fatal(err)
	}

	if result.Requests[0].UpdateTextStyle.TextStyle.Link.Heading.Id != "h.real" {
		t.Fatal(result)
	}

	result, err = s.Format(context.Background(), core.Access{}, FormatInput{DocumentID: "doc", Tab: "T", Segment: "h", PlanOnly: true, FormatOptions: FormatOptions{Code: true}})
	if err != nil || result.Requests[0].UpdateTextStyle.Range.SegmentId != "h" || result.Requests[0].UpdateTextStyle.Range.StartIndex != 0 {
		t.Fatal(result, err)
	}
}

func TestPlainWritePlanUsesReadAuthorizationAndRevision(t *testing.T) {
	writes := 0

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			writes++

			t.Error("planning mutated Google")
		}

		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(documentFixture))
	}))
	defer srv.Close()
	s := Service{Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/"}

	reg := registry.New()
	if err := s.Register(reg); err != nil {
		t.Fatal(err)
	}
	op, _ := reg.Get("docs_write")

	raw := json.RawMessage(`{"account":"p","document_id":"doc","tab":"Second","replace":true,"text":"new","bold":true,"plan_only":true}`)
	if err := op.Validate(raw); err != nil {
		t.Fatal("read plan needs UUID", err)
	}

	if _, effect, err := op.Resolve(raw); err != nil || effect != "read" {
		t.Fatal(effect, err)
	}

	result, err := op.Invoke(context.Background(), core.Access{}, raw)
	if err != nil {
		t.Fatal(err)
	}

	plan := result.(*PlannedDocBatch)
	if plan.Applied || plan.RequiredRevisionID != "revision-1" || len(plan.Requests) != 3 || plan.Requests[0].DeleteContentRange.Range.EndIndex != 4 || plan.Requests[1].InsertText.Text != "new" || writes != 0 {
		t.Fatal(plan, writes)
	}

	for _, extra := range []string{`"markdown":true`, `"pageless":true`, `"page_size":"A4"`} {
		if err := op.Validate(json.RawMessage(`{"account":"p","document_id":"doc","text":"new","plan_only":true,` + extra + `}`)); err == nil {
			t.Fatal("unsupported source batch accepted", extra)
		}
	}
}
