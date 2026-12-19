package gmail

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/ledger"
	"github.com/carlos-sarmiento/googs/internal/registry"
	"github.com/carlos-sarmiento/googs/internal/tracking"
)

func TestTrackingPreflightReleasesEveryStagedInput(t *testing.T) {
	for _, mode := range []string{"unconfigured", "multiple_without_split", "non_html"} {
		t.Run(mode, func(t *testing.T) {
			a := access()
			store := newStore(t)
			body := stage(t, store, a, "gmail.send", []byte("body"))
			attachment := stage(t, store, a, "gmail.send", []byte{1, 2, 3})
			writes := 0

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { writes++; w.WriteHeader(500) }))
			defer srv.Close()
			key, _ := tracking.GenerateKey()
			s := Service{Accounts: testProvider{client: srv.Client()}, Transfers: store, Endpoint: srv.URL + "/", Tracking: map[string]TrackingConfig{a.Account.Alias: {WorkerURL: "https://track.example.test", Key: key}}}
			in := ComposeInput{Track: true, To: "recipient@example.test", BodyHTMLUploadID: body, UploadIDs: []string{attachment}}

			switch mode {
			case "unconfigured":
				s.Tracking = nil
			case "multiple_without_split":
				in.To += ",second@example.test"
			case "non_html":
				in.BodyHTMLUploadID = ""
				in.BodyUploadID = body
			}
			_, e := s.Send(context.Background(), a, in)

			var before *core.BeforeEffectError
			if e == nil || !errors.As(e, &before) || writes != 0 {
				t.Fatal("tracking validation made provider writes", e, writes)
			}

			for _, id := range []string{body, attachment} {
				m, e := store.Status(t.Context(), id, a)
				if e != nil || m.Status != "ready" {
					t.Fatal("failed preflight retained claimed input", m, e)
				}
			}
		})
	}
}

func TestTrackedPartialSendSurvivesProductionLedgerAndRestart(t *testing.T) {
	a := access()
	store := newStore(t)
	body := stage(t, store, a, "gmail.send", []byte("<p>Tracked body</p>"))
	sends := 0

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sends++

		w.Header().Set("Content-Type", "application/json")

		if sends == 1 {
			w.Write([]byte(`{"id":"confirmed-message","threadId":"thread"}`))
			return
		}

		w.WriteHeader(503)
		w.Write([]byte(`{"error":{"message":"delivery uncertain"}}`))
	}))
	defer srv.Close()
	key, _ := tracking.GenerateKey()
	s := Service{Accounts: testProvider{client: srv.Client()}, Transfers: store, Endpoint: srv.URL + "/", Tracking: map[string]TrackingConfig{a.Account.Alias: {WorkerURL: "https://track.example.test", Key: key}}}

	reg := registry.New()
	if e := s.Register(reg); e != nil {
		t.Fatal(e)
	}
	op, _ := reg.Get("gmail_send")
	requestID := "10000000-0000-4000-8000-000000000003"

	input, _ := json.Marshal(map[string]any{"account": "personal", "request_id": requestID, "to": "alice@example.test,bob@example.test,carol@example.test", "subject": "Tracked", "track": true, "track_split": true, "body_html_upload_id": body})
	if e := op.Validate(input); e != nil {
		t.Fatalf("fixture arguments invalid: %v", e)
	}
	ledgerPath := filepath.Join(t.TempDir(), "mutations.sqlite")

	mutationLog, e := ledger.Open(ledgerPath, 7*24*time.Hour, 100)
	if e != nil {
		t.Fatal(e)
	}

	for attempt := 0; attempt < 2; attempt++ {
		value, callErr := mutationLog.Execute(context.Background(), a, op.ID, requestID, json.RawMessage(input), func(ctx context.Context) (any, error) {
			return op.Invoke(ctx, a, input)
		})

		envelope := map[string]any{"result": value}
		if callErr != nil {
			envelope["error"] = core.PublicError(callErr)
		}

		encoded, iterErr := json.Marshal(envelope)
		if iterErr != nil {
			t.Fatal(iterErr)
		}

		if !strings.Contains(string(encoded), "confirmed-message") || !strings.Contains(string(encoded), "alice@example.test") || !strings.Contains(string(encoded), "tracking_id") {
			t.Errorf("attempt %d lost confirmed outcomes needed for reconciliation: %s", attempt, encoded)
		}

		if sends != 2 {
			t.Fatalf("attempt %d replayed uncertain sends: %d", attempt, sends)
		}

		if attempt == 0 {
			if iterErr = mutationLog.Close(); iterErr != nil {
				t.Fatal(iterErr)
			}

			mutationLog, iterErr = ledger.Open(ledgerPath, 7*24*time.Hour, 100)
			if iterErr != nil {
				t.Fatal(iterErr)
			}
		}
	}

	defer mutationLog.Close()

	m, e := store.Status(t.Context(), body, a)
	if e != nil || m.Status != "claimed" {
		t.Fatal("uncertain split input became replayable", m, e)
	}
}
