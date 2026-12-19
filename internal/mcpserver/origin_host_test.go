package mcpserver

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
)

// mcpPost sends one signed MCP POST and reports the answered status, headers,
// body and the number of redirects seen. Redirects are never followed: a
// Host-built redirect must surface to the client as a 3xx answer it would then
// have to sign a second Nebartva attestation for.
func mcpPost(t *testing.T, srv *httptest.Server, path, host string, origins []string, body string) (int, http.Header, []byte, int) {
	t.Helper()

	req, e := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+path, strings.NewReader(body))
	if e != nil {
		t.Fatal(e)
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("MCP-Protocol-Version", "2025-06-18")
	req.Header.Set("Nebartva-Request", "session")

	if host != "" {
		req.Host = host
	}

	for _, o := range origins {
		req.Header.Add("Origin", o)
	}
	redirects := 0
	client := *srv.Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error {
		redirects++
		return http.ErrUseLastResponse
	}

	resp, e := client.Do(req)
	if e != nil {
		t.Fatal(e)
	}
	defer resp.Body.Close()

	data, e := io.ReadAll(resp.Body)
	if e != nil {
		t.Fatal(e)
	}

	return resp.StatusCode, resp.Header, data, redirects
}

// TestMCPAliasHostServedDirectlyAndForeignOriginRejected pins the delivered
// behaviour: trust is the proxy socket peer, not the Host header, so an alias
// Host is served directly by the protected MCP handler, while any Origin that is
// not byte-for-byte the configured public origin is refused before MCP dispatch
// and before the authority is asked anything.
func TestMCPAliasHostServedDirectlyAndForeignOriginRejected(t *testing.T) {
	var calls atomic.Int64

	r := registry.New()
	if e := registry.Add(r, registry.Descriptor{ID: "notes.read", Name: "notes_read", Product: "notes", Effect: "read"}, func(context.Context, core.Access, registry.AccountInput) (map[string]bool, error) {
		calls.Add(1)
		return map[string]bool{"ok": true}, nil
	}); e != nil {
		t.Fatal(e)
	}
	srv, auth := testServer(t, r)
	call := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"notes_read","arguments":{"account":"personal"}}}`

	for _, tc := range []struct {
		name, path, host, target string
		origins                  []string
	}{
		{"alias host", "/mcp", "other.example", "/mcp", nil},
		{"internal name with port", "/mcp", "googs.internal:8080", "/mcp", nil},
		{"loopback name with port", "/mcp", "127.0.0.1:9000", "/mcp", nil},
		{"alias host with exact origin", "/mcp", "other.example", "/mcp", []string{"https://googs.example"}},
		{"exact origin", "/mcp", "googs.example", "/mcp", []string{"https://googs.example"}},
		{"read route alias host", "/mcp/read", "googs.internal", "/mcp/read", nil},
	} {
		before, checks := calls.Load(), auth.checks.Load()

		status, header, body, redirects := mcpPost(t, srv, tc.path, tc.host, tc.origins, call)
		if status != 200 || redirects != 0 || header.Get("Location") != "" {
			t.Errorf("%s: status %d, redirects %d, location %q, want a direct 200: %s", tc.name, status, redirects, header.Get("Location"), body)
			continue
		}

		if strings.Contains(string(body), `"isError":true`) {
			t.Errorf("%s: MCP error: %s", tc.name, body)
			continue
		}

		if calls.Load() != before+1 {
			t.Errorf("%s: tool dispatches %d, want %d", tc.name, calls.Load(), before+1)
		}

		if auth.checks.Load() != checks+1 {
			t.Errorf("%s: authority asked %d times, want exactly one fresh check", tc.name, auth.checks.Load()-checks)
		}
		// The signed request is attested against the raw request target, never a
		// URL rebuilt from the alias Host.
		if got := auth.last().PathQuery; got != tc.target {
			t.Errorf("%s: attested path_query %q, want %q", tc.name, got, tc.target)
		}
	}

	for _, tc := range []struct {
		name    string
		origins []string
	}{
		{"foreign origin", []string{"https://evil.example"}},
		{"slash-suffixed origin", []string{"https://googs.example/"}},
		{"duplicate origin", []string{"https://googs.example", "https://googs.example"}},
		{"null origin", []string{"null"}},
		{"empty origin", []string{""}},
		{"uppercase host in origin", []string{"https://Googs.example"}},
		{"origin with default port", []string{"https://googs.example:443"}},
		{"two different origins", []string{"https://googs.example", "https://evil.example"}},
	} {
		before, checks := calls.Load(), auth.checks.Load()
		// Host stays an alias, so only the Origin can be behind the refusal.
		status, _, body, redirects := mcpPost(t, srv, "/mcp", "other.example", tc.origins, call)
		if status != 403 {
			t.Errorf("%s: status %d, want 403: %s", tc.name, status, body)
		}

		if redirects != 0 {
			t.Errorf("%s: answered %d redirects, want none", tc.name, redirects)
		}

		if calls.Load() != before {
			t.Errorf("%s: reached tool dispatch", tc.name)
		}

		if auth.checks.Load() != checks {
			t.Errorf("%s: reached MCP authentication", tc.name)
		}

		var payload struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		if json.Unmarshal(body, &payload) != nil || payload.Error.Code != "origin_rejected" {
			t.Errorf("%s: unexpected body %s", tc.name, body)
		}
	}

	// The trailing-slash form is a route miss, not a Host-built redirect, so a
	// client is never pushed onto a URL it must attest again.
	if status, header, _, redirects := mcpPost(t, srv, "/mcp/", "other.example", nil, call); status != 404 || redirects != 0 || header.Get("Location") != "" {
		t.Errorf("trailing slash: status %d, redirects %d, location %q", status, redirects, header.Get("Location"))
	}
}
