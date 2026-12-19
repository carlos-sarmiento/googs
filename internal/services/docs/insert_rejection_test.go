package docs

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/ledger"
)

func TestInsertRejectionPreservesNoEffectAndReplay(t *testing.T) {
	for _, tc := range []struct {
		name, revision, code string
		status, writes       int
	}{
		{"stale revision", "stale", "conflict", 200, 0},
		{"atomic invalid batch", "r1", "invalid_argument", 400, 1},
		{"ambiguous server failure", "r1", "outcome_unknown", 503, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writes := 0

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")

				if r.Method == "GET" {
					fmt.Fprint(w, compositeDoc)
					return
				}

				writes++

				w.WriteHeader(tc.status)
				fmt.Fprintf(w, `{"error":{"code":%d,"message":"private-provider-body"}}`, tc.status)
			}))
			defer srv.Close()
			s := Service{Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/"}
			in := InsertInput{DocumentID: "doc", InsertPlacement: InsertPlacement{AtEnd: true}, Content: "new text", RequiredRevisionID: tc.revision}

			path := filepath.Join(t.TempDir(), "ledger.db")
			for attempt := 0; attempt < 2; attempt++ {
				l, err := ledger.Open(path, 7*24*time.Hour, 10)
				if err != nil {
					t.Fatal(err)
				}
				_, err = l.Execute(context.Background(), core.Access{Principal: core.Principal{AgentID: "test", SessionFingerprint: "session"}, Account: core.Account{Subject: "123"}}, "docs.insert", "10000000-0000-4000-8000-000000000001", in, func(ctx context.Context) (any, error) { return s.Insert(ctx, core.Access{}, in) })
				l.Close()

				public := core.PublicError(err)
				if err == nil || public.Code != tc.code || public.Retryable || strings.Contains(public.Message, "private-provider-body") {
					t.Fatalf("unexpected error: %+v", public)
				}
			}

			if writes != tc.writes {
				t.Fatalf("provider writes=%d want=%d", writes, tc.writes)
			}
		})
	}
}
