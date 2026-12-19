package docs

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/carlos-sarmiento/googs/internal/core"
)

func TestCommentPollCursorPagesDedupAndFilterBinding(t *testing.T) {
	calls := 0

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++

		q := r.URL.Query()
		if q.Get("pageSize") != "7" || q.Get("startModifiedTime") == "" {
			t.Error(q)
		}

		w.Header().Set("Content-Type", "application/json")

		if q.Get("pageToken") == "" {
			w.Write([]byte(`{"comments":[{"id":"a","modifiedTime":"2026-11-03T10:00:00Z"}],"nextPageToken":"p2"}`))
		} else {
			w.Write([]byte(`{"comments":[{"id":"b","modifiedTime":"2026-11-03T10:00:00Z"},{"id":"hidden","resolved":true,"modifiedTime":"2026-11-03T10:00:01Z"}]}`))
		}
	}))
	defer srv.Close()
	s := Service{Accounts: provider{srv.Client()}, DriveEndpoint: srv.URL + "/"}
	in := CommentPollInput{CommentListInput: CommentListInput{DocumentID: "doc", Since: "2026-11-03T10:00:00Z", Max: 7}}

	out, err := s.CommentPoll(context.Background(), core.Access{}, in)
	if err != nil || len(out.Items) != 2 || out.Cursor.Watermark != "2026-11-03T10:00:01Z" || len(out.Cursor.SeenIDs) != 1 || out.Cursor.SeenIDs[0] != "hidden" || calls != 2 {
		t.Fatal(out, err, calls)
	}
	in.Since = ""
	in.Cursor = &out.Cursor

	again, err := s.CommentPoll(context.Background(), core.Access{}, in)
	if err != nil || len(again.Items) != 0 || !again.Complete {
		t.Fatal(again, err)
	}

	in.IncludeResolved = true
	if _, err := s.CommentPoll(context.Background(), core.Access{}, in); err == nil {
		t.Fatal("cursor filter mismatch accepted")
	}
	in.IncludeResolved = false

	in.DocumentID = "other"
	if _, err := s.CommentPoll(context.Background(), core.Access{}, in); err == nil {
		t.Fatal("cross-document cursor accepted")
	}
}

func TestCommentPollRepeatsBoundedlyAndCancels(t *testing.T) {
	calls := 0

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++

		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"comments":[]}`))
	}))
	defer srv.Close()
	s := Service{Accounts: provider{srv.Client()}, DriveEndpoint: srv.URL + "/"}

	_, err := s.CommentPoll(context.Background(), core.Access{}, CommentPollInput{CommentListInput: CommentListInput{DocumentID: "doc", Since: "2026-11-03T10:00:00Z"}, MaxIterations: 3, IntervalMS: 1})
	if err != nil || calls != 3 {
		t.Fatal(err, calls)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := s.CommentPoll(ctx, core.Access{}, CommentPollInput{CommentListInput: CommentListInput{DocumentID: "doc"}}); err == nil {
		t.Fatal("cancelled poll succeeded")
	}
}
