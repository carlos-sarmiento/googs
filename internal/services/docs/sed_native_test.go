package docs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	api "google.golang.org/api/docs/v1"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/docssed"
	"github.com/carlos-sarmiento/googs/internal/parity"
	"github.com/carlos-sarmiento/googs/internal/registry"
)

func TestSedStructuralNativeWireAndStagedLifecycle(t *testing.T) {
	store, a := transferStore(t)
	ctx := context.Background()
	stage := func(script string) string {
		sum := sha256.Sum256([]byte(script))

		m, e := store.PrepareUpload(ctx, a, "docs.sed", "docs", "script.sed", "text/plain", int64(len(script)), hex.EncodeToString(sum[:]))
		if e != nil {
			t.Fatal(e)
		}

		if _, e = store.Receive(ctx, m.ID, nil, strings.NewReader(script), func([32]byte) (core.Access, error) { return a, nil }); e != nil {
			t.Fatal(e)
		}

		return m.ID
	}
	var batches []api.BatchUpdateDocumentRequest
	fail := false

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if r.Method == "GET" {
			w.Write([]byte(inspectedDocument()))
			return
		}
		var b api.BatchUpdateDocumentRequest
		json.NewDecoder(r.Body).Decode(&b)
		batches = append(batches, b)

		if fail {
			w.WriteHeader(503)
			w.Write([]byte(`{"error":{"message":"uncertain"}}`))

			return
		}

		w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	s := Service{Accounts: provider{srv.Client()}, Transfers: store, Endpoint: srv.URL + "/"}
	id := stage("# test script\ns/|1|[1,1]/**new**/\ny/x/y/\n")

	out, e := s.Sed(ctx, a, SedInput{DocumentID: "doc", Tab: "First", UploadID: id})
	if e != nil || out.Expressions != 2 || len(batches) != 2 {
		t.Fatal(out, e, batches)
	}

	if batches[0].WriteControl.RequiredRevisionId != "revision-1" || batches[0].Requests[0].DeleteContentRange.Range.StartIndex != 11 || batches[0].Requests[1].InsertText.Text != "new" || !batches[0].Requests[2].UpdateTextStyle.TextStyle.Bold {
		t.Fatal(batches[0])
	}

	if batches[1].Requests[0].ReplaceAllText.TabsCriteria.TabIds[0] != "first" {
		t.Fatal(batches[1])
	}

	m, _ := store.Status(ctx, id, a)
	if m.Status != "consumed" {
		t.Fatal(m)
	}

	bad := stage("x/unsupported/")
	if _, e = s.Sed(ctx, a, SedInput{DocumentID: "doc", UploadID: bad}); e == nil {
		t.Fatal("bad script accepted")
	}

	m, _ = store.Status(ctx, bad, a)
	if m.Status != "ready" {
		t.Fatal("parse failure did not restore", m)
	}

	for _, expr := range []string{"s/|1|[row:+1]//", "s/|1|[1,1]/unmerge/", "s/|1|//", "d/First/", "1s/First/{b c=red}/"} {
		if _, e = s.Sed(ctx, a, SedInput{DocumentID: "doc", Tab: "First", Expression: expr}); e != nil {
			t.Fatal(expr, e)
		}
	}
	fail = true

	uncertain := stage("s/First/Changed/")
	if _, e = s.Sed(ctx, a, SedInput{DocumentID: "doc", Tab: "First", UploadID: uncertain}); e == nil {
		t.Fatal("provider error ignored")
	}

	m, _ = store.Status(ctx, uncertain, a)
	if m.Status != "claimed" {
		t.Fatal("ambiguous script restored", m)
	}
}

func TestSedBraceUTF16AndZeroFormatting(t *testing.T) {
	in := SedInput{DocumentID: "doc", Expression: "s/x/😀{b=é}/"}

	p, e := in.parsed()
	if e != nil {
		t.Fatal(e)
	}
	l := loaded{id: "tab"}
	_ = l

	actions, e := docssed.PlanMatches(docssed.DocumentSegment{TextRuns: []docssed.DocumentTextRun{{Text: "x", StartIndex: 1, EndIndex: 2}}}, p[0])
	if e != nil {
		t.Fatal(e)
	}

	r, e := sedActionRequests(actions[0], "tab")
	if e != nil {
		t.Fatal(e)
	}
	found := false

	for _, q := range r {
		if q.UpdateTextStyle != nil && q.UpdateTextStyle.TextStyle.Bold {
			found = true

			if q.UpdateTextStyle.Range.StartIndex != 3 || q.UpdateTextStyle.Range.EndIndex != 4 || q.UpdateTextStyle.Range.TabId != "tab" {
				t.Fatal(q.UpdateTextStyle)
			}
		}
	}

	if !found {
		t.Fatal("inline bold missing")
	}
}

func TestSedNativeChipsTOCCommentsAndFallbackVisibility(t *testing.T) {
	var batch api.BatchUpdateDocumentRequest
	var comments []map[string]any
	fixture := strings.Replace(inspectedDocument(), `"namedStyleType":"HEADING_2"`, `"namedStyleType":"HEADING_2","headingId":"h.heading"`, 1)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if r.Method == "GET" {
			w.Write([]byte(fixture))
			return
		}

		if strings.Contains(r.URL.Path, "comments") {
			var c map[string]any
			json.NewDecoder(r.Body).Decode(&c)
			comments = append(comments, c)

			w.Write([]byte(`{"id":"comment"}`))

			return
		}

		json.NewDecoder(r.Body).Decode(&batch)
		w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	s := Service{Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/", DriveEndpoint: srv.URL + "/"}
	ctx := context.Background()

	a := core.Access{}
	for _, tc := range []struct {
		expr string
		kind string
	}{{"s~First~{u=chip://person/person@example.com}~", "person"}, {"s~First~{u=chip://date/2026-11-04}~", "date"}, {"s~First~{u=chip://file/file-id}~", "file"}} {
		if _, e := s.Sed(ctx, a, SedInput{DocumentID: "doc", Tab: "First", Expression: tc.expr}); e != nil {
			t.Fatal(tc.expr, e)
		}
		last := batch.Requests[len(batch.Requests)-1]

		switch tc.kind {
		case "person":
			if last.InsertPerson == nil || last.InsertPerson.Location.TabId != "first" || last.InsertPerson.PersonProperties.Email != "person@example.com" {
				t.Fatal(last)
			}
		case "date":
			if last.InsertDate == nil || last.InsertDate.DateElementProperties.Timestamp != "2026-11-04T00:00:00Z" {
				t.Fatal(last)
			}
		case "file":
			if last.InsertRichLink == nil || !strings.Contains(last.InsertRichLink.RichLinkProperties.Uri, "file-id") {
				t.Fatal(last)
			}
		}
	}

	if _, e := s.Sed(ctx, a, SedInput{DocumentID: "doc", Tab: "Second", Expression: "s~X~{u=chip://person/person@example.com}~"}); e != nil {
		t.Fatal(e)
	}

	last := batch.Requests[len(batch.Requests)-1]
	if last.InsertPerson == nil || last.InsertPerson.Location.TabId != "second" || last.InsertPerson.Location.Index != 3 {
		t.Fatal("chip lost selected-tab UTF16 location", last)
	}

	out, e := s.Sed(ctx, a, SedInput{DocumentID: "doc", Tab: "First", Expression: "s~First~{toc=2}~"})
	if e != nil || len(out.Warnings) == 0 {
		t.Fatal(out, e)
	}
	linked := false

	for _, r := range batch.Requests {
		if r.UpdateTextStyle != nil && r.UpdateTextStyle.TextStyle.Link != nil && r.UpdateTextStyle.TextStyle.Link.Heading != nil {
			linked = true

			if r.UpdateTextStyle.TextStyle.Link.Heading.Id != "h.heading" {
				t.Fatal(r)
			}
		}
	}

	if !linked {
		t.Fatal("TOC heading link missing", batch)
	}

	out, e = s.Sed(ctx, a, SedInput{DocumentID: "doc", Tab: "First", Expression: `s~First~{b "=needs review}~`})
	if e != nil || len(comments) != 1 || comments[0]["content"] != "needs review" {
		t.Fatal(out, e, comments)
	}

	out, e = s.Sed(ctx, a, SedInput{DocumentID: "doc", Tab: "First", Expression: "s~First~{u=chip://dropdown/Draft|Review|Done}~"})
	if e != nil || len(out.Warnings) == 0 {
		t.Fatal(out, e)
	}

	if batch.Requests[1].InsertText.Text != "Draft / Review / Done" {
		t.Fatal(batch)
	}
}

func TestSedPolicyRejectsLocalPathsAndReadPreviews(t *testing.T) {
	r := registry.New()
	if e := (&Service{}).Register(r); e != nil {
		t.Fatal(e)
	}

	d, _ := r.Get("docs_sed")
	if d.Effect != "destructive" || !d.MutatesProvider || !d.AcceptsUpload || d.Preflight == nil {
		t.Fatal(d)
	}

	for _, raw := range []string{`{"account":"a","request_id":"id","document_id":"doc","file":"/tmp/secret.sed"}`, `{"account":"a","request_id":"id","document_id":"doc","expression":"s/a/b/","plan_only":true}`} {
		if e := d.Validate(json.RawMessage(raw)); e == nil {
			t.Fatal("unsafe script surface", raw)
		}
	}

	if e := d.Validate(json.RawMessage(`{"account":"a","request_id":"id","document_id":"doc","upload_id":"owned"}`)); e != nil {
		t.Fatal(e)
	}
	store, a := transferStore(t)
	id := stageText(t, store, a, "s/a/b/")

	s := Service{Transfers: store}
	if _, e := s.Sed(context.Background(), a, SedInput{DocumentID: "doc", UploadID: id}); e == nil {
		t.Fatal("wrong operation script accepted")
	}

	m, _ := store.Status(t.Context(), id, a)
	if m.Status != "ready" {
		t.Fatal("wrong binding changed upload", m)
	}
}

type sedScopeProvider struct {
	client      *http.Client
	rejectDrive bool
}

func (p sedScopeProvider) Client(a core.Account, scopes ...string) (*http.Client, error) {
	for _, scope := range scopes {
		if p.rejectDrive && strings.Contains(scope, "/auth/drive") {
			return nil, core.E("insufficient_scope", 403, "Drive scope required")
		}
	}

	return p.client, nil
}

func TestSedCommentPreflightAndNoTextPartialEffect(t *testing.T) {
	calls, comments := 0, 0

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++

		if r.Method == "GET" {
			w.Write([]byte(documentFixture))
			return
		}

		if !strings.Contains(r.URL.Path, "comments") {
			t.Error("unexpected Docs mutation", r.URL.Path)
		}

		comments++

		w.WriteHeader(503)
		w.Write([]byte(`{"error":{"message":"uncertain"}}`))
	}))
	defer srv.Close()
	in := SedInput{DocumentID: "doc", Expression: `s~^~{"=review}~`}
	s := Service{Accounts: sedScopeProvider{srv.Client(), true}, Endpoint: srv.URL + "/", DriveEndpoint: srv.URL + "/"}
	_, e := s.Sed(context.Background(), core.Access{}, in)

	var before *core.BeforeEffectError
	if e == nil || !errors.As(e, &before) || calls != 0 {
		t.Fatal("Drive scope not preflighted", e, calls)
	}
	s.Accounts = sedScopeProvider{srv.Client(), false}
	_, e = s.Sed(context.Background(), core.Access{}, in)

	before = nil
	if e == nil || errors.As(e, &before) || comments != 1 {
		t.Fatal("attempted comment incorrectly marked safe", e, comments)
	}
}

func TestSedMatchesAcrossAdjacentStyledRuns(t *testing.T) {
	var b api.BatchUpdateDocumentRequest
	fixture := `{"documentId":"doc","revisionId":"r1","body":{"content":[{"startIndex":1,"endIndex":7,"paragraph":{"elements":[{"startIndex":1,"endIndex":3,"textRun":{"content":"Fi","textStyle":{"bold":true}}},{"startIndex":3,"endIndex":7,"textRun":{"content":"rst\n"}}]}}]}}`

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			w.Write([]byte(fixture))
			return
		}

		json.NewDecoder(r.Body).Decode(&b)
		w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	s := Service{Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/"}
	for _, expr := range []string{"s/First/new/", "1s/First/new/"} {
		out, e := s.Sed(context.Background(), core.Access{}, SedInput{DocumentID: "doc", Expression: expr})
		if e != nil || out.Replacements != 1 || len(b.Requests) < 2 {
			t.Fatal(expr, out, e)
		}

		if b.Requests[0].DeleteContentRange.Range.StartIndex != 1 || b.Requests[0].DeleteContentRange.Range.EndIndex != 6 {
			t.Fatal(b)
		}
	}
}

func TestSedParityReviewMatchesSchema(t *testing.T) {
	b, e := os.ReadFile("../../../testdata/parity-evidence/docs-sed-parity-reviews.json")
	if e != nil {
		t.Fatal(e)
	}

	var reviews map[string]parity.Review
	if e = json.Unmarshal(b, &reviews); e != nil {
		t.Fatal(e)
	}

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
		if row.ID == "docs.sed" && row.State != "qualified" {
			t.Fatal(row.Gaps)
		}
	}

	if report.Qualified != 1 {
		t.Fatal(report.Qualified)
	}
}
