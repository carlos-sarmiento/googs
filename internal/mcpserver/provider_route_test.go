package mcpserver

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
)

// Google cannot present a Nebartva assertion or an infrastructure client cert.
// The image-only capability route must work without either while normal MCP
// and transfer routes retain their independent authorization requirements.
func TestProviderImageHTTPRouteRequiresExactCapabilityNotNebartva(t *testing.T) {
	srv, authority := testServer(t, registry.New())
	app := srv.Config.Handler.(*Server)
	a := core.Access{Principal: core.Principal{AgentID: "test", RuntimeID: "runtime", SessionFingerprint: "session"}, Account: core.Account{Alias: "personal", Subject: "123"}}
	data := []byte{0x89, 'P', 'N', 'G', 0, 255}
	sum := sha256.Sum256(data)

	m, err := app.Transfers.PrepareUpload(t.Context(), a, "slides.insert-image", "slides", "image.png", "image/png", int64(len(data)), hex.EncodeToString(sum[:]))
	if err != nil {
		t.Fatal(err)
	}

	if _, err = app.Transfers.Receive(t.Context(), m.ID, nil, bytes.NewReader(data), func([32]byte) (core.Access, error) { return a, nil }); err != nil {
		t.Fatal(err)
	}

	target, revoke, err := app.Transfers.ProviderURL(t.Context(), m.ID, a, "slides.insert-image")
	if err != nil {
		t.Fatal(err)
	}
	defer revoke()

	u, err := url.Parse(target)
	if err != nil {
		t.Fatal(err)
	}
	// If this route reaches normal authorization, the request will fail.
	authority.denied.Store(true)

	for _, method := range []string{http.MethodHead, http.MethodGet, http.MethodGet} {
		req, _ := http.NewRequestWithContext(t.Context(), method, srv.URL+u.Path, nil)

		resp, doErr := srv.Client().Do(req)
		if doErr != nil {
			t.Fatal(doErr)
		}
		got, readErr := io.ReadAll(resp.Body)
		resp.Body.Close()

		if readErr != nil || resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "image/png" || resp.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("provider fetch failed: %s %d %v", method, resp.StatusCode, readErr)
		}

		if method == http.MethodHead && len(got) != 0 || method == http.MethodGet && !bytes.Equal(got, data) {
			t.Fatalf("provider response bytes changed: %s %x", method, got)
		}
	}

	for _, tc := range []struct {
		method, path string
		status       int
	}{
		{http.MethodGet, "/mcp/transfers/provider/" + strings.Repeat("0", 64), http.StatusNotFound},
		{http.MethodGet, u.Path + "?other=1", http.StatusNotFound},
		{http.MethodGet, u.Path + "/content", http.StatusNotFound},
		{http.MethodPut, u.Path, http.StatusMethodNotAllowed},
	} {
		req, _ := http.NewRequestWithContext(t.Context(), tc.method, srv.URL+tc.path, nil)

		resp, doErr := srv.Client().Do(req)
		if doErr != nil {
			t.Fatal(doErr)
		}

		resp.Body.Close()

		if resp.StatusCode != tc.status {
			t.Fatalf("%s %s = %d, want %d", tc.method, tc.path, resp.StatusCode, tc.status)
		}
	}

	revoke()

	revoked, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+u.Path, nil)
	if err != nil {
		t.Fatal(err)
	}

	resp, err := srv.Client().Do(revoked)
	if err != nil {
		t.Fatal(err)
	}

	resp.Body.Close()

	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("revoked provider URL remains accessible: %d", resp.StatusCode)
	}
}
