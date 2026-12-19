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

func TestCommentNativePayloadsPaginationLocateAndActions(t *testing.T) {
	var actions []string
	var creates, deletes int

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if strings.Contains(r.URL.Path, "/documents/") {
			w.Write([]byte(documentFixture))
			return
		}

		if r.Method == "DELETE" {
			deletes++

			w.WriteHeader(204)

			return
		}

		if r.Method == "POST" {
			var b map[string]any
			json.NewDecoder(r.Body).Decode(&b)

			if strings.HasSuffix(r.URL.Path, "/replies") {
				action, _ := b["action"].(string)
				actions = append(actions, action)

				if b["content"] != "message" {
					t.Error(b)
				}

				w.Write([]byte(`{"id":"reply"}`))

				return
			}

			creates++

			if b["content"] != "comment" || b["anchor"] != "native-anchor" || b["quotedFileContent"].(map[string]any)["value"] != "First" {
				t.Error(b)
			}

			w.Write([]byte(`{"id":"created"}`))

			return
		}

		if strings.HasSuffix(r.URL.Path, "/comments") {
			if r.URL.Query().Get("startModifiedTime") == "2020-01-01T00:00:00Z" {
				w.Write([]byte(`{"comments":[]}`))
				return
			}

			if r.URL.Query().Get("pageSize") != "2" || r.URL.Query().Get("startModifiedTime") != "2026-01-01T00:00:00Z" {
				t.Error(r.URL.String())
			}

			if r.URL.Query().Get("pageToken") == "" {
				w.Write([]byte(`{"comments":[{"id":"resolved","resolved":true},{"id":"one","quotedFileContent":{"value":"First"}}],"nextPageToken":"next"}`))
			} else {
				w.Write([]byte(`{"comments":[{"id":"two","quotedFileContent":{"value":"First"}}]}`))
			}

			return
		}

		w.Write([]byte(`{"id":"one","content":"comment","quotedFileContent":{"value":"First"}}`))
	}))
	defer srv.Close()
	s := Service{Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/", DriveEndpoint: srv.URL + "/"}
	ctx := context.Background()
	a := core.Access{}

	out, e := s.Comments(ctx, a, CommentListInput{DocumentID: "doc", All: true, Max: 2, Since: "2026-01-01T00:00:00Z", Locate: true, Tab: "First", FailEmpty: true})
	if e != nil || len(out.Items) != 2 || !out.Complete || len(out.Locations["one"].Matches) != 1 {
		t.Fatal(out, e)
	}

	page, e := s.Comments(ctx, a, CommentListInput{DocumentID: "doc", Page: "next", Max: 2, Since: "2026-01-01T00:00:00Z", IncludeResolved: true})
	if e != nil || len(page.Items) != 1 || !page.Complete {
		t.Fatal(page, e)
	}

	if _, e = s.Comments(ctx, a, CommentListInput{DocumentID: "doc", Since: "2020-01-01T00:00:00Z", FailEmpty: true}); e == nil {
		t.Fatal("fail-empty ignored")
	}

	comment, e := s.Comment(ctx, a, CommentGetInput{DocumentID: "doc", CommentID: "one"})
	if e != nil || comment.Id != "one" || comment.Content != "comment" {
		t.Fatal(comment, e)
	}

	location, e := s.CommentLocate(ctx, a, CommentLocateInput{CommentGetInput: CommentGetInput{DocumentID: "doc", CommentID: "one"}, Tab: "First", MatchCase: true, NormalizeWhitespace: true})
	if e != nil || len(location.Matches) != 1 || location.Matches[0].TabID != "first" {
		t.Fatal(location, e)
	}

	if _, e = s.CommentAdd(ctx, a, CommentCreateInput{DocumentID: "doc", Content: "comment", Quoted: "First", Anchor: "native-anchor"}); e != nil {
		t.Fatal(e)
	}

	if _, e = s.CommentReply(ctx, a, CommentReplyInput{DocumentID: "doc", CommentID: "one", Content: "message"}); e != nil {
		t.Fatal(e)
	}
	reg := registry.New()
	s.Register(reg)

	for _, action := range []string{"resolve", "reopen"} {
		op, _ := reg.Get("docs_comments_" + action)
		if _, e = op.Invoke(ctx, a, json.RawMessage(`{"account":"personal","request_id":"id","document_id":"doc","comment_id":"one","message":"message"}`)); e != nil {
			t.Fatal(e)
		}
	}

	if _, e = s.CommentDelete(ctx, a, CommentDeleteInput{DocumentID: "doc", CommentID: "one"}); e != nil {
		t.Fatal(e)
	}

	if creates != 1 || deletes != 1 || strings.Join(actions, ",") != ",resolve,reopen" {
		t.Fatal(creates, deletes, actions)
	}
}

func TestCellAppendMarkdownTargetsExistingCell(t *testing.T) {
	var batch api.BatchUpdateDocumentRequest

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if r.Method == "GET" {
			w.Write([]byte(inspectedDocument()))
			return
		}

		json.NewDecoder(r.Body).Decode(&batch)
		w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	s := Service{Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/"}
	if _, e := s.Cell(context.Background(), core.Access{}, CellInput{DocumentID: "doc", Tab: "First", TableIndex: -1, Row: 1, Col: 1, Append: true, Content: "**new**", Format: "markdown"}); e != nil {
		t.Fatal(e)
	}

	if batch.WriteControl.RequiredRevisionId != "revision-1" || len(batch.Requests) < 2 {
		t.Fatal(batch)
	}

	if batch.Requests[0].InsertText == nil || batch.Requests[0].InsertText.Text != "\nnew" || batch.Requests[0].InsertText.Location.TabId != "first" {
		t.Fatal(batch.Requests[0])
	}

	for _, r := range batch.Requests {
		if r.DeleteContentRange != nil {
			t.Fatal("append deleted existing text")
		}
	}
}
