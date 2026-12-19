package docs

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/carlos-sarmiento/googs/internal/parity"

	api "google.golang.org/api/docs/v1"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
)

func inspectedDocument() string {
	var doc map[string]any
	json.Unmarshal([]byte(documentFixture), &doc)
	tab := doc["tabs"].([]any)[0].(map[string]any)["documentTab"].(map[string]any)
	tab["headers"] = map[string]any{"header": map[string]any{"headerId": "header", "content": []any{map[string]any{"startIndex": 0, "endIndex": 7, "paragraph": map[string]any{"elements": []any{map[string]any{"startIndex": 0, "endIndex": 7, "textRun": map[string]any{"content": "Header\n"}}}}}}}}
	tab["footers"] = map[string]any{"footer": map[string]any{"footerId": "footer", "content": []any{}}}
	tab["namedRanges"] = map[string]any{"Selection": map[string]any{"namedRanges": []any{map[string]any{"name": "Selection", "namedRangeId": "named", "ranges": []any{map[string]any{"startIndex": 1, "endIndex": 6, "tabId": "first"}}}}}}
	paragraph := tab["body"].(map[string]any)["content"].([]any)[0].(map[string]any)["paragraph"].(map[string]any)
	paragraph["paragraphStyle"] = map[string]any{"namedStyleType": "HEADING_2"}
	first := paragraph["elements"].([]any)[0].(map[string]any)["textRun"].(map[string]any)
	first["suggestedTextStyleChanges"] = map[string]any{"suggestion": map[string]any{"textStyle": map[string]any{"bold": true}, "textStyleSuggestionState": map[string]any{"boldSuggested": true}}}

	paragraph["elements"] = append(paragraph["elements"].([]any), map[string]any{"startIndex": 7, "endIndex": 8, "inlineObjectElement": map[string]any{"inlineObjectId": "image"}})
	tab["inlineObjects"] = map[string]any{"image": map[string]any{"objectId": "image", "inlineObjectProperties": map[string]any{"embeddedObject": map[string]any{"title": "Image", "imageProperties": map[string]any{"contentUri": "https://image.example"}}}}}
	body := tab["body"].(map[string]any)
	body["content"] = append(body["content"].([]any), map[string]any{"startIndex": 8, "endIndex": 15, "table": map[string]any{"rows": 1, "columns": 1, "tableRows": []any{map[string]any{"tableCells": []any{map[string]any{"startIndex": 10, "endIndex": 14, "content": []any{map[string]any{"startIndex": 11, "endIndex": 13, "paragraph": map[string]any{"elements": []any{map[string]any{"startIndex": 11, "endIndex": 13, "textRun": map[string]any{"content": "x\n"}}}}}}}}}}}})
	b, _ := json.Marshal(doc)

	return string(b)
}

func TestReadInspectionsAndSegmentSearchPreserveSelectedTab(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(inspectedDocument()))
	}))
	defer srv.Close()
	s := Service{Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/"}
	a := core.Access{}
	ctx := context.Background()

	for _, kind := range []string{"header.list", "footer.list", "named-range.list", "headings.list", "images.list", "tables.list", "suggestions.list"} {
		t.Run(kind, func(t *testing.T) {
			in := InspectInput{GetInput: GetInput{DocumentID: "doc", Tab: "First"}}
			if kind == "headings.list" {
				in.Level = 2
			}

			if kind == "named-range.list" {
				in.Name = "Selection"
			}

			out, e := s.inspect(ctx, a, in, kind)
			if e != nil || len(out.Items) == 0 {
				t.Fatal(kind, out, e)
			}
		})
	}

	projection, e := s.Structure(ctx, a, GetInput{DocumentID: "doc", Tab: "Second"})
	if e != nil || len(projection.Tabs) != 1 || projection.Tabs[0].TabID != "second" {
		t.Fatal(projection, e)
	}

	out, e := s.Find(ctx, a, FindInput{GetInput: GetInput{DocumentID: "doc", Tab: "First"}, Text: "header", Segment: "header", MatchCase: false, NormalizeWhitespace: true, All: true, FailEmpty: true})
	if e != nil || len(out.Matches) != 1 || out.Matches[0].StartIndex != 0 || out.Segment != "header" || out.RevisionID != "revision-1" {
		t.Fatal(out, e)
	}

	if _, e = s.Find(ctx, a, FindInput{GetInput: GetInput{DocumentID: "doc", Tab: "First"}, Text: "absent", FailEmpty: true}); e == nil {
		t.Fatal("fail_empty ignored")
	}

	info, e := s.Raw(ctx, a, GetInput{DocumentID: "doc"})
	if e != nil || info.DocumentId != "doc" || info.Title != "Example" || info.RevisionId != "revision-1" {
		t.Fatal(info, e)
	}
}

func TestRawJSONPreservesUnknownValuesAndNestedTabProjection(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("includeTabsContent") != "true" {
			t.Error(r.URL.String())
		}

		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"documentId":"doc","title":"Title","futureRoot":{"zero":0,"disabled":false},"tabs":[{"tabProperties":{"tabId":"first","title":"First"},"documentTab":{"body":{"wrong":true}},"childTabs":[{"tabProperties":{"tabId":"nested","title":"Nested"},"documentTab":{"body":{"unknown":[],"empty":""},"futureTab":{"zero":0,"disabled":false}}}]}]}`))
	}))
	defer srv.Close()
	s := Service{Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/"}

	out, e := s.RawJSON(context.Background(), core.Access{}, GetInput{DocumentID: "doc", Tab: "Nested"})
	if e != nil || string(out["futureTab"]) != `{"zero":0,"disabled":false}` || string(out["body"]) != `{"unknown":[],"empty":""}` || out["tabs"] != nil {
		t.Fatal(out, e)
	}

	all, e := s.RawJSON(context.Background(), core.Access{}, GetInput{DocumentID: "doc", AllTabs: true})
	if e != nil || all["tabs"] == nil || all["futureRoot"] == nil {
		t.Fatal(all, e)
	}
}

func TestCatNumberedSmartChipsAndRaw(t *testing.T) {
	fixture := `{"documentId":"doc","title":"Title","body":{"content":[{"startIndex":1,"endIndex":20,"paragraph":{"elements":[{"textRun":{"content":"text ","textStyle":{"link":{"url":"https://text.example"}}}},{"person":{"personProperties":{"name":"Person","email":"person@example.com"}}},{"dateElement":{"dateElementProperties":{"displayText":"Today"}}},{"richLink":{"richLinkProperties":{"title":"File","uri":"https://file.example"}}},{"textRun":{"content":"\n"}}]}}]}}`

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(fixture))
	}))
	defer srv.Close()
	s := Service{Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/"}

	out, e := s.Cat(context.Background(), core.Access{}, CatInput{GetInput: GetInput{DocumentID: "doc"}, Chips: true, Numbered: true})
	if e != nil || len(out.Tabs) != 1 {
		t.Fatal(out, e)
	}

	for _, part := range []string{"[1]", "[text ](https://text.example)", "@Person <person@example.com>", "Today", "[File](https://file.example)"} {
		if !strings.Contains(out.Tabs[0].Text, part) {
			t.Fatal(out.Tabs[0].Text, part)
		}
	}

	raw, e := s.Cat(context.Background(), core.Access{}, CatInput{GetInput: GetInput{DocumentID: "doc"}, Raw: true})
	if e != nil || raw.Raw["body"] == nil {
		t.Fatal(raw, e)
	}

	if _, e = s.Get(context.Background(), core.Access{}, GetInput{DocumentID: "doc", MaxBytes: 1}); e == nil {
		t.Fatal("large response without transfer service must fail explicitly")
	}
}

func TestAdditionalDocsPolicyDescriptors(t *testing.T) {
	r := registry.New()
	if e := (&Service{}).Register(r); e != nil {
		t.Fatal(e)
	}

	for _, d := range r.List() {
		if d.Product != "docs" || d.Preflight == nil {
			t.Fatal(d.ID)
		}

		if d.Effect == "read" && d.MutatesProvider {
			t.Fatal(d.ID)
		}

		if d.Effect != "read" && !d.MutatesProvider {
			t.Fatal(d.ID)
		}
	}

	for _, name := range []string{"docs_clear", "docs_comments_delete", "docs_batch_update"} {
		d, _ := r.Get(name)
		if d.Effect != "destructive" {
			t.Fatal(name)
		}
	}
}

func TestClearAndCopyAndEditWireSemantics(t *testing.T) {
	var batches []api.BatchUpdateDocumentRequest

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if r.Method == "GET" {
			w.Write([]byte(documentFixture))
			return
		}

		if strings.HasSuffix(r.URL.Path, "/copy") {
			var body map[string]any
			json.NewDecoder(r.Body).Decode(&body)

			if body["name"] != "Copy" || body["parents"].([]any)[0] != "folder" || r.URL.Query().Get("supportsAllDrives") != "true" {
				t.Error(body, r.URL.String())
			}

			w.Write([]byte(`{"id":"copy"}`))

			return
		}
		var b api.BatchUpdateDocumentRequest
		json.NewDecoder(r.Body).Decode(&b)
		batches = append(batches, b)

		w.Write([]byte(`{"documentId":"doc"}`))
	}))
	defer srv.Close()
	s := Service{Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/", DriveEndpoint: srv.URL + "/"}
	ctx := context.Background()

	a := core.Access{}
	if _, e := s.Clear(ctx, a, ClearInput{DocumentID: "doc"}); e != nil {
		t.Fatal(e)
	}

	r := batches[0].Requests[0].DeleteContentRange.Range
	if r.StartIndex != 1 || r.EndIndex != 6 || r.TabId != "first" || batches[0].WriteControl.RequiredRevisionId != "revision-1" {
		t.Fatal(batches[0])
	}

	if _, e := s.Copy(ctx, a, CopyInput{DocumentID: "doc", Title: "Copy", Parent: "folder"}); e != nil {
		t.Fatal(e)
	}

	if _, e := s.Replace(ctx, a, ReplaceInput{DocumentID: "doc", Find: "First", Replace: "Next", MatchCase: true}); e != nil {
		t.Fatal(e)
	}

	replace := batches[1].Requests[0].ReplaceAllText
	if replace.ContainsText.Text != "First" || !replace.ContainsText.MatchCase || replace.ReplaceText != "Next" {
		t.Fatal(replace)
	}
}

func TestDocsFieldReviewsMatchSchemas(t *testing.T) {
	inventoryBytes, e := os.ReadFile("../../../testdata/parity-evidence/operation-inventory.json")
	if e != nil {
		t.Fatal(e)
	}

	reviewBytes, e := os.ReadFile("../../../testdata/parity-evidence/docs-parity-reviews.json")
	if e != nil {
		t.Fatal(e)
	}
	var inv parity.Inventory
	var reviews map[string]parity.Review

	if e = json.Unmarshal(inventoryBytes, &inv); e != nil {
		t.Fatal(e)
	}

	if e = json.Unmarshal(reviewBytes, &reviews); e != nil {
		t.Fatal(e)
	}

	r := registry.New()
	if e = (&Service{}).Register(r); e != nil {
		t.Fatal(e)
	}

	report, e := parity.Analyze(inv, r, reviews)
	if e != nil {
		t.Fatal(e)
	}

	for _, row := range report.Operations {
		if _, reviewed := reviews[row.ID]; reviewed && row.State != "qualified" {
			t.Error(row.ID, row.Gaps)
		}
	}

	if report.Qualified != len(reviews) {
		t.Fatal(report.Qualified, len(reviews))
	}
}

func TestCatLargeTextUsesOwnedHTTPDownload(t *testing.T) {
	store, a := transferStore(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(documentFixture)) }))
	defer srv.Close()
	s := Service{Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/", Transfers: store}

	out, e := s.Cat(context.Background(), a, CatInput{GetInput: GetInput{DocumentID: "doc", AllTabs: true, MaxBytes: 1}})
	if e != nil || out.TextTransfer == nil || len(out.Tabs) != 3 {
		t.Fatal(out, e)
	}

	for _, tab := range out.Tabs {
		if tab.Text != "" {
			t.Fatal("large content leaked inline")
		}
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		m, statusErr := store.Status(t.Context(), out.TextTransfer.ID, a)
		if statusErr != nil {
			t.Fatal(statusErr)
		}

		if m.Status == "ready" {
			break
		}

		time.Sleep(5 * time.Millisecond)
	}

	f, _, e := store.OpenDownload(t.Context(), out.TextTransfer.ID, a)
	if e != nil {
		t.Fatal(e)
	}
	defer f.Close()

	b, e := io.ReadAll(f)
	if e != nil || !strings.Contains(string(b), "😀X") || !strings.Contains(string(b), "Nested") {
		t.Fatal(string(b), e)
	}
	wrong := a

	wrong.Account.Subject = "another-user"
	if _, _, e = store.OpenDownload(t.Context(), out.TextTransfer.ID, wrong); e == nil {
		t.Fatal("cross-owner download")
	}
}

func TestTypedMutationPlansDoNotApplyAndCompose(t *testing.T) {
	var batch api.BatchUpdateDocumentRequest
	posts := 0

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		posts++

		json.NewDecoder(r.Body).Decode(&batch)
		w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	s := Service{Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/"}

	r := registry.New()
	if e := s.Register(r); e != nil {
		t.Fatal(e)
	}
	d, _ := r.Get("docs_tabs_delete")
	raw := json.RawMessage(`{"account":"personal","document_id":"doc","request":{"tabId":"tab"},"required_revision_id":"revision-1","plan_only":true}`)

	_, effect, e := d.Resolve(raw)
	if e != nil || effect != "read" {
		t.Fatal(effect, e)
	}

	if e = d.Validate(raw); e != nil {
		t.Fatal(e)
	}

	v, e := d.Invoke(context.Background(), core.Access{}, raw)
	if e != nil {
		t.Fatal(e)
	}

	p := v.(*PlannedDocBatch)
	if posts != 0 || p.Applied || len(p.Requests) != 1 || p.RequiredRevisionID != "revision-1" {
		t.Fatal(posts, p)
	}

	if _, e = s.Batch(context.Background(), core.Access{}, BatchInput{DocumentID: "doc", Requests: p.Requests, RequiredRevisionID: p.RequiredRevisionID}); e != nil {
		t.Fatal(e)
	}

	if posts != 1 || batch.WriteControl.RequiredRevisionId != "revision-1" || batch.Requests[0].DeleteTab.TabId != "tab" {
		t.Fatal(posts, batch)
	}
}
