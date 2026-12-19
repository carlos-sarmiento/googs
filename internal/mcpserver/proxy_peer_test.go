package mcpserver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlos-sarmiento/googs/internal/browserauth"
	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/ledger"
	"github.com/carlos-sarmiento/googs/internal/registry"
	"github.com/carlos-sarmiento/googs/internal/transfers"
)

// peerServer builds a server whose trusted proxy is not loopback, so each test
// chooses the socket peer through RemoteAddr instead of inheriting 127.0.0.1.
func peerServer(t *testing.T, proxies []string) (*Server, *testAuthority, *atomic.Int64) {
	t.Helper()
	var calls atomic.Int64

	r := registry.New()
	if e := registry.Add(r, registry.Descriptor{ID: "notes.read", Name: "notes_read", Product: "notes", Effect: "read"}, func(context.Context, core.Access, registry.AccountInput) (map[string]bool, error) {
		calls.Add(1)
		return map[string]bool{"ok": true}, nil
	}); e != nil {
		t.Fatal(e)
	}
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

	app := &Server{Registry: r, Accounts: map[string]core.Account{"personal": {Alias: "personal", Subject: "123"}}, Authority: auth, Profile: "test", PublicOrigin: "https://googs.example", TrustedProxyIPs: proxies, Transfers: store, Ledger: mutations}
	if e = app.Init(); e != nil {
		t.Fatal(e)
	}

	return app, auth, &calls
}

func peerCall(t *testing.T, app *Server, peer string, header http.Header) *httptest.ResponseRecorder {
	t.Helper()

	body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"notes_read","arguments":{"account":"personal"}}}`
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp", strings.NewReader(body))
	req.RemoteAddr = peer
	req.Host = "googs.internal:8080"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("MCP-Protocol-Version", "2025-06-18")
	req.Header.Set("Nebartva-Request", "session")

	for name, values := range header {
		for _, v := range values {
			req.Header.Add(name, v)
		}
	}
	w := httptest.NewRecorder()
	app.ServeHTTP(w, req)

	return w
}

// TestMCPBoundaryIsTheProxyPeer pins the trust boundary: only the configured
// proxy socket peer reaches MCP, forwarded headers never stand in for it, and an
// IPv4-mapped spelling matches on either side.
func TestMCPBoundaryIsTheProxyPeer(t *testing.T) {
	app, auth, calls := peerServer(t, []string{"192.0.2.10"})
	for _, peer := range []string{"192.0.2.10:41000", "[::ffff:192.0.2.10]:41000"} {
		if w := peerCall(t, app, peer, nil); w.Code != 200 || strings.Contains(w.Body.String(), `"isError":true`) {
			t.Errorf("proxy peer %s: status %d: %s", peer, w.Code, w.Body.String())
		}
	}
	before, checks := calls.Load(), auth.checks.Load()

	spoof := http.Header{"X-Forwarded-For": {"192.0.2.10"}, "X-Real-Ip": {"192.0.2.10"}, "Forwarded": {"for=192.0.2.10"}, "Origin": {"https://googs.example"}}
	for _, peer := range []string{"192.0.2.11:41000", "127.0.0.1:41000", "[::ffff:192.0.2.11]:41000"} {
		w := peerCall(t, app, peer, spoof)
		if w.Code != 403 || !strings.Contains(w.Body.String(), "proxy_required") {
			t.Errorf("peer %s: status %d, want 403 proxy_required: %s", peer, w.Code, w.Body.String())
		}
	}

	if calls.Load() != before || auth.checks.Load() != checks {
		t.Error("an untrusted peer reached authentication or tool dispatch")
	}

	mapped, _, _ := peerServer(t, []string{"::ffff:192.0.2.10"})
	if w := peerCall(t, mapped, "192.0.2.10:41000", nil); w.Code != 200 {
		t.Errorf("IPv4-mapped configured proxy refused the IPv4 peer: %d", w.Code)
	}

	empty, _, _ := peerServer(t, nil)
	if w := peerCall(t, empty, "192.0.2.10:41000", nil); w.Code != 403 {
		t.Errorf("no trusted proxy admitted a peer: %d", w.Code)
	}
}

// TestProxyOnlyConfigurationServesMCPAndDeniesConsole pins the MCP-only
// deployment: browser.trusted_proxy_ips set with no allowed groups passes the
// real config validation, serves signed MCP from the reverse proxy peer, and denies
// every console request, even one carrying complete identity headers.
func TestProxyOnlyConfigurationServesMCPAndDeniesConsole(t *testing.T) {
	cfg := browserauth.Config{TrustedProxyIPs: []string{"192.0.2.10"}, Directory: t.TempDir()}
	if e := cfg.Validate(); e != nil {
		t.Fatalf("proxy-only browser configuration refused: %v", e)
	}

	browser, e := browserauth.New(cfg, "https://googs.example")
	if e != nil {
		t.Fatal(e)
	}
	app, auth, calls := peerServer(t, cfg.TrustedProxyIPs)
	app.Browser = browser
	app.UI = http.FileServer(http.Dir(cfg.Directory))

	if w := peerCall(t, app, "192.0.2.10:41000", nil); w.Code != 200 || strings.Contains(w.Body.String(), `"isError":true`) || calls.Load() != 1 || auth.checks.Load() != 1 {
		t.Fatalf("signed MCP from the proxy: status %d, dispatches %d: %s", w.Code, calls.Load(), w.Body.String())
	}

	for _, path := range []string{"/", "/api/admin/session"} {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)

		req.RemoteAddr = "192.0.2.10:41000"
		for k, v := range map[string]string{"Remote-User": "123", "Remote-Groups": "admins"} {
			req.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		app.ServeHTTP(w, req)

		if w.Code != 401 {
			t.Errorf("console %s with login disabled: status %d, want 401: %s", path, w.Code, w.Body.String())
		}
	}
}

func TestMCPRefusesAZonedTrustedProxy(t *testing.T) {
	app := &Server{Registry: registry.New(), Accounts: map[string]core.Account{"personal": {Alias: "personal"}}, Authority: &testAuthority{}, Profile: "test", PublicOrigin: "https://googs.example", TrustedProxyIPs: []string{"fe80::1%eth0"}, Transfers: &transfers.Store{}, Ledger: &ledger.Store{}}
	if e := app.Init(); e == nil || !strings.Contains(e.Error(), "zone ID") {
		t.Fatalf("zoned proxy: %v", e)
	}
}
