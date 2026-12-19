package docs

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	api "google.golang.org/api/docs/v1"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
)

func TestNativeDateFileAndRulePlacementPlans(t *testing.T) {
	var batches []api.BatchUpdateDocumentRequest

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if r.Method == "GET" {
			if strings.Contains(r.URL.Path, "/files/") {
				w.Write([]byte(`{"id":"file","webViewLink":"https://docs.google.com/spreadsheets/d/file/edit"}`))
				return
			}

			w.Write([]byte(documentFixture))

			return
		}
		var batch api.BatchUpdateDocumentRequest
		json.NewDecoder(r.Body).Decode(&batch)
		batches = append(batches, batch)

		w.Write([]byte(`{"documentId":"doc"}`))
	}))
	defer srv.Close()
	s := Service{Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/", DriveEndpoint: srv.URL + "/"}

	reg := registry.New()
	if e := s.Register(reg); e != nil {
		t.Fatal(e)
	}

	cases := []struct{ name, input string }{
		{"docs_insert_date_chip", `{"account":"p","request_id":"id","document_id":"doc","tab":"Nested","date":"2026-11-04","format":"iso","at_end":true}`},
		{"docs_insert_file_chip", `{"account":"p","request_id":"id","document_id":"doc","tab":"Second","file_id":"file","index":3}`},
		{"docs_insert_horizontal_rule", `{"account":"p","request_id":"id","document_id":"doc","tab":"Nested","at":"Nested","match_case":true,"occurrence":1}`},
	}
	for _, tc := range cases {
		op, ok := reg.Get(tc.name)
		if !ok {
			t.Fatal(tc.name)
		}

		value, e := op.Invoke(context.Background(), core.Access{}, json.RawMessage(tc.input))
		if e != nil || !value.(*PlannedDocBatch).Applied {
			t.Fatal(tc.name, e)
		}
		planned := strings.TrimSuffix(tc.input, "}") + `,"plan_only":true}`

		product, effect, e := op.Resolve(json.RawMessage(planned))
		if e != nil || product != "docs" || effect != "read" {
			t.Fatal(product, effect, e)
		}
		before := len(batches)

		value, e = op.Invoke(context.Background(), core.Access{}, json.RawMessage(planned))
		if e != nil || value.(*PlannedDocBatch).Applied || len(batches) != before || len(value.(*PlannedDocBatch).Requests) == 0 {
			t.Fatal("plan changed provider", e)
		}
	}

	if len(batches) != 3 {
		t.Fatal(batches)
	}

	for _, b := range batches {
		if b.WriteControl.RequiredRevisionId != "revision-1" {
			t.Fatal("missing revision")
		}
	}

	date := batches[0].Requests[0].InsertDate
	if date.Location.TabId != "child" || date.Location.Index != 7 || date.DateElementProperties.DateFormat != "DATE_FORMAT_ISO8601" || date.DateElementProperties.Timestamp != "2026-11-04T00:00:00Z" {
		t.Fatal(date)
	}

	file := batches[1].Requests[0].InsertRichLink
	if file.Location.TabId != "second" || file.Location.Index != 3 || file.RichLinkProperties.Uri != "https://docs.google.com/spreadsheets/d/file/edit" {
		t.Fatal(file)
	}

	if len(batches[2].Requests) != 2 || batches[2].Requests[0].InsertText.Location.Index != 1 || batches[2].Requests[1].UpdateParagraphStyle.ParagraphStyle.BorderBottom == nil {
		t.Fatal(batches[2])
	}

	if _, e := s.InsertDateChip(context.Background(), core.Access{}, MediaChipInput{DocumentID: "doc", Date: "not-a-date"}); e == nil {
		t.Fatal("invalid date accepted")
	}
}

func TestImagePlacementPlaceholderAndAspectRatio(t *testing.T) {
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
	for _, mode := range []string{"before", "after", "replace", "end"} {
		in := ImageInput{DocumentID: "doc", Tab: "Nested", URL: "https://image.example/image.png", Width: 120}

		switch mode {
		case "before":
			in.Before = "Nested"
		case "after":
			in.After = "Nested"
		case "replace":
			in.At = "Nested"
		case "end":
			in.At = "end"
		}

		if _, e := s.InsertImage(context.Background(), core.Access{}, in); e != nil {
			t.Fatal(mode, e)
		}
		last := batch.Requests[len(batch.Requests)-1].InsertInlineImage

		want := int64(1)
		if mode == "after" || mode == "end" {
			want = 7
		}

		if last.Location.Index != want || last.Location.TabId != "child" || last.ObjectSize.Width.Magnitude != 120 || last.ObjectSize.Height != nil {
			t.Fatal(mode, last)
		}

		if mode == "replace" {
			if len(batch.Requests) != 2 || batch.Requests[0].DeleteContentRange.Range.EndIndex != 7 {
				t.Fatal(batch)
			}
		} else if len(batch.Requests) != 1 {
			t.Fatal(batch)
		}
	}
}

func TestReplaceImageMatchesAltSubstringAndPreservesBounds(t *testing.T) {
	var batch api.BatchUpdateDocumentRequest

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if r.Method == "GET" {
			var doc api.Document
			json.Unmarshal([]byte(documentFixture), &doc)
			doc.Tabs[0].DocumentTab.InlineObjects = map[string]api.InlineObject{"image": {ObjectId: "image", InlineObjectProperties: &api.InlineObjectProperties{EmbeddedObject: &api.EmbeddedObject{Title: "My SUNSET photo"}}}}
			json.NewEncoder(w).Encode(doc)

			return
		}

		json.NewDecoder(r.Body).Decode(&batch)
		w.Write([]byte(`{"documentId":"doc"}`))
	}))
	defer srv.Close()

	s := Service{Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/"}
	if _, e := s.ReplaceImage(context.Background(), core.Access{}, ImageInput{DocumentID: "doc", Tab: "First", MatchAlt: "sunset", URL: "https://image.example/new.png"}); e != nil {
		t.Fatal(e)
	}

	replace := batch.Requests[0].ReplaceImage
	if replace.ImageObjectId != "image" || replace.TabId != "first" || replace.ImageReplaceMethod != "CENTER_CROP" {
		t.Fatal(replace)
	}
}

type mediaReadOnlyProvider struct{ client *http.Client }

func (p mediaReadOnlyProvider) Client(_ core.Account, scopes ...string) (*http.Client, error) {
	for _, scope := range scopes {
		if scope == api.DocumentsScope {
			return nil, invalid("write scope forbidden in plan")
		}
	}

	return p.client, nil
}

func TestMediaPlansUseReadOnlyProviderScope(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			t.Error("plan attempted mutation")
		}

		w.Header().Set("Content-Type", "application/json")

		if strings.Contains(r.URL.Path, "/files/") {
			w.Write([]byte(`{"id":"file"}`))
			return
		}

		w.Write([]byte(documentFixture))
	}))
	defer srv.Close()
	s := Service{Accounts: mediaReadOnlyProvider{srv.Client()}, Endpoint: srv.URL + "/", DriveEndpoint: srv.URL + "/"}

	for _, kind := range []string{"date", "file", "rule"} {
		in := MediaChipInput{DocumentID: "doc", Tab: "Nested", PlanOnly: true}
		if kind == "date" {
			in.Date = "2026-11-04"
		}

		if kind == "file" {
			in.FileID = "file"
		}

		if _, e := s.mediaChip(context.Background(), core.Access{}, in, kind); e != nil {
			t.Fatal(kind, e)
		}
	}
}
