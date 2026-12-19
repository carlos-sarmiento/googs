package sheets

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/ledger"
	"github.com/carlos-sarmiento/googs/internal/transfers"
)

func TestValuesUpdateRejectsInvalidRangeWithoutLosingReplaySafety(t *testing.T) {
	for _, tc := range []struct {
		name, code string
		status     int
		followup   bool
	}{
		{"missing sheet", "invalid_argument", 400, false},
		{"ambiguous update", "outcome_unknown", 503, false},
		{"followup rejection after values written", "outcome_unknown", 400, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writes := 0

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")

				if r.Method == "PUT" {
					writes++

					if tc.followup {
						fmt.Fprint(w, `{"updatedRange":"Tab!A1","updatedCells":1}`)
						return
					}
				}

				w.WriteHeader(tc.status)
				fmt.Fprintf(w, `{"error":{"code":%d,"message":"private-provider-body"}}`, tc.status)
			}))
			defer srv.Close()
			s := Service{Accounts: &provider{client: srv.Client()}, Endpoint: srv.URL + "/"}
			in := UpdateInput{SpreadsheetID: "book", Range: "Missing!A1", Values: [][]any{{"x"}}, FailOnFormulaError: tc.followup}

			path := filepath.Join(t.TempDir(), "ledger.db")
			for attempt := 0; attempt < 2; attempt++ {
				l, err := ledger.Open(path, 7*24*time.Hour, 10)
				if err != nil {
					t.Fatal(err)
				}
				_, err = l.Execute(context.Background(), core.Access{Principal: core.Principal{AgentID: "test", SessionFingerprint: "session"}, Account: core.Account{Subject: "123"}}, "sheets.update", "10000000-0000-4000-8000-000000000001", in, func(ctx context.Context) (any, error) { return s.Update(ctx, core.Access{}, in) })
				l.Close()

				public := core.PublicError(err)
				if err == nil || public.Code != tc.code || public.Retryable || strings.Contains(public.Message, "private-provider-body") {
					t.Fatalf("unexpected error: %+v", public)
				}
			}

			if writes != 1 {
				t.Fatalf("provider writes=%d want=1", writes)
			}
		})
	}
}

func TestRejectedValuesUpdateRestoresStagedUpload(t *testing.T) {
	store, err := transfers.Open(t.TempDir(), "https://googs.example", transfers.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	a := core.Access{Principal: core.Principal{AgentID: "test", SessionFingerprint: "session"}, Account: core.Account{Subject: "123"}, ExpiresAt: time.Now().Add(time.Hour)}
	data := []byte(`[[1]]`)
	sum := sha256.Sum256(data)

	m, err := store.PrepareUpload(t.Context(), a, "sheets.update", "sheets", "data.json", "application/json", int64(len(data)), hex.EncodeToString(sum[:]))
	if err != nil {
		t.Fatal(err)
	}

	if _, err = store.Receive(context.Background(), m.ID, nil, bytes.NewReader(data), func([32]byte) (core.Access, error) { return a, nil }); err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(400)
		fmt.Fprint(w, `{"error":{"code":400,"message":"Unable to parse range"}}`)
	}))
	defer srv.Close()

	s := Service{Accounts: &provider{client: srv.Client()}, Transfers: store, Endpoint: srv.URL + "/"}
	if _, err = s.Update(context.Background(), a, UpdateInput{SpreadsheetID: "book", Range: "Missing!A1", UploadID: m.ID}); err == nil || core.PublicError(err).Code != "invalid_argument" {
		t.Fatalf("unexpected error: %v", err)
	}

	status, err := store.Status(t.Context(), m.ID, a)
	if err != nil || status.Status != "ready" {
		t.Fatalf("rejected upload stranded: %+v %v", status, err)
	}
}
