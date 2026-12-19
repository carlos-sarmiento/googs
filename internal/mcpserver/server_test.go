package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/ledger"
	"github.com/carlos-sarmiento/googs/internal/nebartva"
	"github.com/carlos-sarmiento/googs/internal/registry"
	"github.com/carlos-sarmiento/googs/internal/transfers"
)

// testAuthority counts every authorization it is asked about and records the
// last observed request binding, so a test can prove a rejected request never
// reached MCP authentication, and that a signed POST /mcp is attested against the
// raw request target rather than a URL rebuilt from Host.
type testAuthority struct {
	denied   atomic.Bool
	checks   atomic.Int64
	mu       sync.Mutex
	observed nebartva.Observed
}

func (a *testAuthority) last() nebartva.Observed {
	a.mu.Lock()
	defer a.mu.Unlock()

	return a.observed
}

func (a *testAuthority) Check(_ context.Context, r *http.Request, observed nebartva.Observed, capability *nebartva.Capability) (nebartva.Decision, error) {
	a.checks.Add(1)
	a.mu.Lock()
	a.observed = observed
	a.mu.Unlock()

	if a.denied.Load() {
		return nebartva.Decision{}, core.E("permission_denied", 403, "denied")
	}

	if capability != nil && (capability.Payload["account_id"] != "google:123" || capability.Payload["resource"] != "googs") {
		return nebartva.Decision{}, core.E("permission_denied", 403, "bad account binding")
	}

	return nebartva.Decision{Principal: core.Principal{AgentID: "test", RuntimeID: "runtime", SessionFingerprint: r.Header.Get("Nebartva-Request")}, ExpiresAt: time.Now().Add(time.Hour)}, nil
}

func testServer(t *testing.T, r *registry.Registry) (*httptest.Server, *testAuthority) {
	t.Helper()
	dir := t.TempDir()

	store, e := transfers.Open(filepath.Join(dir, "files"), "https://googs.example", transfers.DefaultLimits())
	if e != nil {
		t.Fatal(e)
	}

	t.Cleanup(func() { store.Close() })

	mutations, e := ledger.Open(filepath.Join(dir, "ledger.db"), 7*24*time.Hour, 100)
	if e != nil {
		t.Fatal(e)
	}

	t.Cleanup(func() { mutations.Close() })
	auth := &testAuthority{}

	app := &Server{Registry: r, Accounts: map[string]core.Account{"personal": {Alias: "personal", Subject: "123"}}, Authority: auth, Profile: "test", PublicOrigin: "https://googs.example", TrustedProxyIPs: []string{"127.0.0.1"}, Transfers: store, Ledger: mutations}
	if e = app.Init(); e != nil {
		t.Fatal(e)
	}
	srv := httptest.NewServer(app)
	t.Cleanup(srv.Close)

	return srv, auth
}

func post(t *testing.T, srv *httptest.Server, path, session, body string) (int, []byte) {
	t.Helper()

	req, e := http.NewRequestWithContext(t.Context(), "POST", srv.URL+path, strings.NewReader(body))
	if e != nil {
		t.Fatal(e)
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("MCP-Protocol-Version", "2025-06-18")
	req.Header.Set("Nebartva-Request", session)

	resp, e := srv.Client().Do(req)
	if e != nil {
		t.Fatal(e)
	}
	defer resp.Body.Close()

	data, e := io.ReadAll(resp.Body)
	if e != nil {
		t.Fatal(e)
	}

	return resp.StatusCode, data
}

func TestDynamicPreviewAndAuthorizedMutationLedger(t *testing.T) {
	type input struct {
		registry.AccountInput
		Apply     bool   `json:"apply,omitempty"`
		RequestID string `json:"request_id,omitempty"`
	}
	r := registry.New()
	var previews, writes atomic.Int64

	descriptor := registry.Descriptor{ID: "contacts.dedupe", Name: "contacts_dedupe", Product: "contacts", Effect: "read", MutatesProvider: true, Resolve: func(b json.RawMessage) (string, string, error) {
		var in input
		json.Unmarshal(b, &in)

		effect := "read"
		if in.Apply {
			effect = "destructive"
		}

		return "contacts", effect, nil
	}}
	if e := registry.Add(r, descriptor, func(_ context.Context, a core.Access, in input) (map[string]bool, error) {
		if in.Apply {
			if a.Capability != "googs.contacts.destructive" {
				t.Error("wrong mutation capability")
			}

			writes.Add(1)
		} else {
			previews.Add(1)
		}

		return map[string]bool{"ok": true}, nil
	}); e != nil {
		t.Fatal(e)
	}
	srv, auth := testServer(t, r)

	preview := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"contacts_dedupe","arguments":{"account":"personal"}}}`
	for i := 0; i < 2; i++ {
		code, b := post(t, srv, "/mcp/read", "session", preview)
		if code != 200 || bytes.Contains(b, []byte(`"isError":true`)) {
			t.Fatal(code, string(b))
		}
	}

	mutation := strings.Replace(preview, `"account":"personal"`, `"account":"personal","apply":true,"request_id":"10000000-0000-4000-8000-000000000001"`, 1)
	if code, _ := post(t, srv, "/mcp/read", "session", mutation); code != 403 {
		t.Fatal("read route accepted write", code)
	}

	if code, _ := post(t, srv, "/mcp/products/photos", "session", mutation); code != 404 {
		t.Fatal("nonexistent product route accepted", code)
	}

	for i := 0; i < 2; i++ {
		code, b := post(t, srv, "/mcp", "session", mutation)
		if code != 200 || bytes.Contains(b, []byte(`"isError":true`)) {
			t.Fatal(code, string(b))
		}
	}

	auth.denied.Store(true)

	if code, _ := post(t, srv, "/mcp", "session", mutation); code != 403 {
		t.Fatal("replay bypassed fresh auth", code)
	}

	if writes.Load() != 1 || previews.Load() != 2 {
		t.Fatal("wrong dispatch counts", writes.Load(), previews.Load())
	}
}

func TestSignedCancellationOnlyAffectsOriginalSession(t *testing.T) {
	type input struct{ registry.AccountInput }
	started := make(chan struct{})

	r := registry.New()
	if e := registry.Add(r, registry.Descriptor{ID: "photos.wait", Name: "photos_wait", Product: "photos", Effect: "read"}, func(ctx context.Context, _ core.Access, _ input) (map[string]bool, error) {
		close(started)
		<-ctx.Done()

		return nil, ctx.Err()
	}); e != nil {
		t.Fatal(e)
	}
	srv, _ := testServer(t, r)
	done := make(chan []byte, 1)

	go func() {
		_, b := post(t, srv, "/mcp", "owner", `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"photos_wait","arguments":{"account":"personal"}}}`)
		done <- b
	}()

	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("handler did not start")
	}

	cancel := `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":7}}`
	if code, _ := post(t, srv, "/mcp", "other", cancel); code != 202 {
		t.Fatal(code)
	}

	select {
	case <-done:
		t.Fatal("another session cancelled request")
	case <-time.After(20 * time.Millisecond):
	}

	if code, _ := post(t, srv, "/mcp", "owner", cancel); code != 202 {
		t.Fatal(code)
	}

	select {
	case b := <-done:
		if len(b) > 0 && !bytes.Contains(b, []byte("cancelled")) {
			t.Fatal(string(b))
		}
	case <-time.After(time.Second):
		t.Fatal("owner cancellation did not complete")
	}
}

func TestAuthenticatedArgumentsPreserveLargeIntegersAndCanonicalReplay(t *testing.T) {
	type input struct {
		registry.MutationInput
		Value int64 `json:"value"`
	}
	var calls atomic.Int64

	r := registry.New()
	if err := registry.Add(r, registry.Descriptor{ID: "test.write", Name: "write", Product: "test", Effect: "write", MutatesProvider: true}, func(_ context.Context, _ core.Access, in input) (map[string]string, error) {
		calls.Add(1)

		if in.Value != 9007199254740993 {
			t.Errorf("integer rounded: %d", in.Value)
		}

		return map[string]string{"ok": "yes"}, nil
	}); err != nil {
		t.Fatal(err)
	}

	srv, _ := testServer(t, r)
	for _, args := range []string{
		`{"account":"personal","request_id":"10000000-0000-4000-8000-000000000010","value":9007199254740993}`,
		`{"value":9007199254740993,"request_id":"10000000-0000-4000-8000-000000000010","account":"personal"}`,
	} {
		code, b := post(t, srv, "/mcp", "session", `{"jsonrpc":"2.0","id":10,"method":"tools/call","params":{"name":"write","arguments":`+args+`}}`)
		if code != 200 || bytes.Contains(b, []byte(`"isError":true`)) {
			t.Fatal(code, string(b))
		}
	}

	if calls.Load() != 1 {
		t.Fatal("equivalent argument order repeated mutation", calls.Load())
	}
}
