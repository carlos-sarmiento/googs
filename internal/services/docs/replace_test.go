package docs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	api "google.golang.org/api/docs/v1"

	"github.com/carlos-sarmiento/googs/internal/core"
)

func TestFindReplaceFirstEmptyAndMarkdownUseExactRevision(t *testing.T) {
	for _, tc := range []struct {
		text, format string
		first        bool
		count        int
	}{{"", "plain", true, 1}, {"**new**", "markdown", false, 6}} {
		var batch api.BatchUpdateDocumentRequest
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")

			if r.Method == "GET" {
				w.Write([]byte(`{"documentId":"doc","revisionId":"r1","body":{"content":[{"startIndex":1,"endIndex":10,"paragraph":{"elements":[{"startIndex":1,"endIndex":10,"textRun":{"content":"old old!\n"}}]}}]}}`))
				return
			}

			json.NewDecoder(r.Body).Decode(&batch)
			w.Write([]byte(`{"documentId":"doc","writeControl":{"requiredRevisionId":"r2"}}`))
		}))
		s := Service{Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/"}

		_, err := s.Replace(context.Background(), core.Access{}, ReplaceInput{DocumentID: "doc", Find: "old", Replace: tc.text, Format: tc.format, First: tc.first, MatchCase: true})
		if err != nil {
			t.Fatal(err)
		}

		if batch.WriteControl.RequiredRevisionId != "r1" || len(batch.Requests) != tc.count {
			t.Fatal(batch.WriteControl, len(batch.Requests))
		}

		if tc.first && (batch.Requests[0].DeleteContentRange.Range.StartIndex != 1 || batch.Requests[0].DeleteContentRange.Range.EndIndex != 4) {
			t.Fatal(batch.Requests[0])
		}

		if !tc.first && batch.Requests[0].DeleteContentRange.Range.StartIndex != 5 {
			t.Fatal("matches not reversed", batch.Requests[0])
		}

		srv.Close()
	}
}

func TestFindReplaceStagedTextAndWrongOperation(t *testing.T) {
	store, a := transferStore(t)
	text := "replacement from upload"
	sum := sha256.Sum256([]byte(text))

	m, err := store.PrepareUpload(t.Context(), a, "docs.find-replace", "docs", "text.txt", "text/plain", int64(len(text)), hex.EncodeToString(sum[:]))
	if err != nil {
		t.Fatal(err)
	}

	if _, err = store.Receive(context.Background(), m.ID, nil, strings.NewReader(text), func([32]byte) (core.Access, error) { return a, nil }); err != nil {
		t.Fatal(err)
	}
	posts := 0

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		posts++
		var b api.BatchUpdateDocumentRequest
		json.NewDecoder(r.Body).Decode(&b)

		if b.Requests[0].ReplaceAllText.ReplaceText != text {
			t.Error(b)
		}

		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"documentId":"doc"}`))
	}))
	defer srv.Close()
	s := Service{Transfers: store, Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/"}

	wrong := stageText(t, store, a, "wrong operation")
	if _, err = s.Replace(context.Background(), a, ReplaceInput{DocumentID: "doc", Find: "old", UploadID: wrong}); err == nil || posts != 0 {
		t.Fatal(err, posts)
	}

	if _, err = s.Replace(context.Background(), a, ReplaceInput{DocumentID: "doc", Find: "old", UploadID: m.ID}); err != nil {
		t.Fatal(err)
	}

	status, err := store.Status(t.Context(), m.ID, a)
	if err != nil || status.Status != "consumed" || posts != 1 {
		t.Fatal(status, err, posts)
	}
}
