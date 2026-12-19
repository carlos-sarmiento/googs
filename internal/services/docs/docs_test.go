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
	"github.com/carlos-sarmiento/googs/internal/registry"
)

type provider struct{ client *http.Client }

func (p provider) Client(core.Account, ...string) (*http.Client, error) { return p.client, nil }

const documentFixture = `{"documentId":"doc","title":"Example","revisionId":"revision-1","tabs":[{"tabProperties":{"tabId":"first","title":"First"},"documentTab":{"body":{"content":[{"startIndex":1,"endIndex":7,"paragraph":{"elements":[{"startIndex":1,"endIndex":7,"textRun":{"content":"First\n"}}]}}]}}},{"tabProperties":{"tabId":"second","title":"Second"},"documentTab":{"body":{"content":[{"startIndex":1,"endIndex":5,"paragraph":{"elements":[{"startIndex":1,"endIndex":5,"textRun":{"content":"😀X\n"}}]}}]}},"childTabs":[{"tabProperties":{"tabId":"child","title":"Nested","parentTabId":"second"},"documentTab":{"body":{"content":[{"startIndex":1,"endIndex":8,"paragraph":{"elements":[{"startIndex":1,"endIndex":8,"textRun":{"content":"Nested\n"}}]}}]}}}]}]}`

func TestReadNestedTabsAndRevisionGuardedWrite(t *testing.T) {
	var batch api.BatchUpdateDocumentRequest

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if r.Method == "GET" {
			if r.URL.Query().Get("includeTabsContent") != "true" {
				t.Error("tabs were not requested")
			}

			w.Write([]byte(documentFixture))

			return
		}

		if r.Method != "POST" || !strings.HasSuffix(r.URL.Path, ":batchUpdate") {
			t.Error(r.Method, r.URL.Path)
		}

		if e := json.NewDecoder(r.Body).Decode(&batch); e != nil {
			t.Error(e)
		}

		w.Write([]byte(`{"documentId":"doc"}`))
	}))
	defer srv.Close()
	s := Service{Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/"}

	reg := registry.New()
	if e := s.Register(reg); e != nil {
		t.Fatal(e)
	}
	get, _ := reg.Get("docs_get")

	value, e := get.Invoke(context.Background(), core.Access{}, json.RawMessage(`{"account":"personal","document_id":"doc","all_tabs":true}`))
	if e != nil {
		t.Fatal(e)
	}

	out := value.(ReadResult)
	if len(out.Tabs) != 3 || out.Tabs[2].Text != "Nested\n" || !out.Complete {
		t.Fatalf("%+v", out)
	}
	write, _ := reg.Get("docs_write")

	_, e = write.Invoke(context.Background(), core.Access{}, json.RawMessage(`{"account":"personal","request_id":"id","document_id":"doc","tab":"Second","text":"new","replace":true}`))
	if e != nil {
		t.Fatal(e)
	}

	if batch.WriteControl == nil || batch.WriteControl.RequiredRevisionId != "revision-1" {
		t.Fatal("unguarded write", batch.WriteControl)
	}

	if len(batch.Requests) != 2 || batch.Requests[0].DeleteContentRange.Range.EndIndex != 4 || batch.Requests[0].DeleteContentRange.Range.TabId != "second" || batch.Requests[1].InsertText.Location.TabId != "second" {
		t.Fatalf("wrong UTF-16 range/tab: %+v", batch.Requests)
	}
}

func TestMarkdownAndUnsafeWriteModes(t *testing.T) {
	reg := registry.New()
	if e := (&Service{}).Register(reg); e != nil {
		t.Fatal(e)
	}

	write, _ := reg.Get("docs_write")
	for _, b := range []string{`{"account":"p","request_id":"id","document_id":"d","text":"x","append":false}`, `{"account":"p","request_id":"id","document_id":"d","text":"x","append":true,"replace":true}`, `{"account":"p","request_id":"id","document_id":"d","text":"![image](file:///tmp/image.png)","markdown":true}`} {
		if e := write.Validate(json.RawMessage(b)); e == nil {
			t.Fatal("unsafe/incomplete write accepted", b)
		}
	}

	if e := write.Validate(json.RawMessage(`{"account":"p","request_id":"id","document_id":"d","text":"# Heading\n\n**bold**","markdown":true}`)); e != nil {
		t.Fatal(e)
	}

	batch, _ := reg.Get("docs_batch_update")
	if batch.Effect != "destructive" {
		t.Fatal("generic batch allows deleting tabs under write grant")
	}
}

func TestFindRangesRetainsUTF16Positions(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(documentFixture)) }))
	defer srv.Close()
	s := Service{Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/"}

	found, e := s.Find(context.Background(), core.Access{}, FindInput{GetInput: GetInput{DocumentID: "doc", Tab: "Second"}, Text: "X", All: true})
	if e != nil {
		t.Fatal(e)
	}

	if len(found.Matches) != 1 || found.Matches[0].StartIndex != 3 || found.Matches[0].EndIndex != 4 || found.Matches[0].TabID != "second" {
		t.Fatal(found)
	}
}

func TestRegistersCapturedSourcePaths(t *testing.T) {
	data, e := os.ReadFile("../../../testdata/parity-evidence/operation-inventory.json")
	if e != nil {
		t.Fatal(e)
	}

	var inventory struct {
		Operations []struct {
			ID string `json:"operation_id"`
		} `json:"operations"`
	}
	if e = json.Unmarshal(data, &inventory); e != nil {
		t.Fatal(e)
	}

	r := registry.New()
	if e := (&Service{}).Register(r); e != nil {
		t.Fatal(e)
	}
	mapped := map[string]bool{}

	for _, d := range r.List() {
		for _, path := range d.Sources {
			mapped[path] = true
		}
	}

	for _, op := range inventory.Operations {
		if strings.HasPrefix(op.ID, "docs.") && !mapped[op.ID] {
			t.Errorf("missing source path %s", op.ID)
		}
	}
}

func TestCommentPaginationAndResolution(t *testing.T) {
	var action string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if r.Method == "GET" {
			if r.URL.Query().Get("pageToken") == "" {
				w.Write([]byte(`{"comments":[{"id":"resolved","resolved":true},{"id":"one","content":"First"}],"nextPageToken":"next"}`))
			} else {
				w.Write([]byte(`{"comments":[{"id":"two","content":"Second"}]}`))
			}

			return
		}

		var body struct {
			Action string `json:"action"`
		}
		if e := json.NewDecoder(r.Body).Decode(&body); e != nil {
			t.Error(e)
		}
		action = body.Action

		w.Write([]byte(`{"id":"reply"}`))
	}))
	defer srv.Close()
	s := Service{Accounts: provider{srv.Client()}, DriveEndpoint: srv.URL + "/"}

	list, e := s.Comments(context.Background(), core.Access{}, CommentListInput{DocumentID: "doc", All: true})
	if e != nil {
		t.Fatal(e)
	}

	if len(list.Items) != 2 || !list.Complete {
		t.Fatal(list)
	}

	r := registry.New()
	if e = s.Register(r); e != nil {
		t.Fatal(e)
	}

	op, _ := r.Get("docs_comments_resolve")
	if _, e = op.Invoke(context.Background(), core.Access{}, json.RawMessage(`{"account":"p","request_id":"id","document_id":"doc","comment_id":"one","message":"Done"}`)); e != nil {
		t.Fatal(e)
	}

	if action != "resolve" {
		t.Fatal(action)
	}
}

func TestStructuralSedRejectedBeforeProvider(t *testing.T) {
	op := SedInput{DocumentID: "doc", Expression: "x/a/b/"}
	if e := op.Validate(); e == nil {
		t.Fatal("unsupported structural expression accepted")
	}

	if e := (SedInput{DocumentID: "doc", Expression: "s/old/new/g"}).Validate(); e != nil {
		t.Fatal(e)
	}
}

func TestInspectionVisitsNestedTabsOnce(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(documentFixture)) }))
	defer srv.Close()

	s := Service{Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/"}
	for _, tc := range []struct {
		selector string
		all      bool
		count    int
	}{{"", true, 3}, {"Second", false, 1}, {"Nested", false, 1}, {"", false, 1}} {
		out, err := s.inspect(context.Background(), core.Access{}, InspectInput{GetInput: GetInput{DocumentID: "doc", Tab: tc.selector, AllTabs: tc.all}}, "paragraphs.list")
		if err != nil {
			t.Fatal(err)
		}

		if len(out.Items) != tc.count {
			t.Fatalf("selector=%q all=%v got %d paragraphs, want %d", tc.selector, tc.all, len(out.Items), tc.count)
		}
	}
}

func TestHorizontalRuleHonorsRevisionAndRejectsIgnoredControls(t *testing.T) {
	var batch api.BatchUpdateDocumentRequest
	calls := 0

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++

		w.Header().Set("Content-Type", "application/json")

		if r.Method == "GET" {
			w.Write([]byte(documentFixture))
			return
		}

		if err := json.NewDecoder(r.Body).Decode(&batch); err != nil {
			t.Error(err)
		}

		w.Write([]byte(`{"documentId":"doc"}`))
	}))
	defer srv.Close()

	s := Service{Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/"}
	for _, in := range []UpdateInput{{DocumentID: "doc", Text: "ignored"}, {DocumentID: "doc", Markdown: true}, {DocumentID: "doc", ReplaceRange: "1:2"}} {
		if _, err := s.HorizontalRule(context.Background(), core.Access{}, in); err == nil {
			t.Fatal("ignored control accepted")
		}
	}

	if calls != 0 {
		t.Fatal("invalid operation reached provider")
	}

	_, err := s.HorizontalRule(context.Background(), core.Access{}, UpdateInput{DocumentID: "doc", Tab: "Nested", RequiredRevisionID: "expected-revision"})
	if err != nil {
		t.Fatal(err)
	}

	if batch.WriteControl == nil || batch.WriteControl.RequiredRevisionId != "expected-revision" {
		t.Fatal("explicit revision ignored")
	}

	if len(batch.Requests) != 2 || batch.Requests[0].InsertText.Location.TabId != "child" {
		t.Fatalf("wrong rule requests: %+v", batch.Requests)
	}
}

func TestImageRejectsInapplicableControlsBeforeProvider(t *testing.T) {
	s := Service{}
	index := int64(1)

	for _, in := range []ImageInput{{DocumentID: "doc", URL: "https://example.com/img", ObjectID: "id"}, {DocumentID: "doc", URL: "https://example.com/img", MatchAlt: "alt"}} {
		if _, err := s.InsertImage(context.Background(), core.Access{}, in); err == nil {
			t.Fatal("replacement selector accepted on insert")
		}
	}

	for _, in := range []ImageInput{{DocumentID: "doc", URL: "https://example.com/img", ObjectID: "id", Index: &index}, {DocumentID: "doc", URL: "https://example.com/img", ObjectID: "id", Width: 20, Height: 20}} {
		if _, err := s.ReplaceImage(context.Background(), core.Access{}, in); err == nil {
			t.Fatal("insertion controls accepted on replace")
		}
	}
}
