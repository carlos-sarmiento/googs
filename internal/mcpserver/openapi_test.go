package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/ledger"
	"github.com/carlos-sarmiento/googs/internal/registry"
	"github.com/carlos-sarmiento/googs/internal/transfers"
)

func openAPITestServer(t *testing.T) (*Server, *httptest.Server) {
	t.Helper()

	r := registry.New()
	if err := registry.Add(r, registry.Descriptor{ID: "gmail.read", Name: "gmail_read", Product: "gmail", Effect: "read"}, func(context.Context, core.Access, registry.AccountInput) (map[string]bool, error) {
		return map[string]bool{}, nil
	}); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()

	store, err := transfers.Open(filepath.Join(dir, "files"), "https://googs.example", transfers.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { store.Close() })

	mutations, err := ledger.Open(filepath.Join(dir, "ledger.db"), 7*24*time.Hour, 100)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { mutations.Close() })

	app := &Server{Registry: r, Accounts: map[string]core.Account{"personal": {Alias: "personal", Subject: "123"}}, Authority: &testAuthority{}, Profile: "test", PublicOrigin: "https://googs.example", TrustedProxyIPs: []string{"127.0.0.1"}, Transfers: store, Ledger: mutations}
	if err = app.Init(); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(app)
	t.Cleanup(srv.Close)

	return app, srv
}

type openAPIResult struct {
	StatusCode int
	Header     http.Header
}

func openAPIDo(t *testing.T, srv *httptest.Server, method, path string, header http.Header) (openAPIResult, []byte) {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), method, srv.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}

	for k, v := range header {
		req.Header[k] = v
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)

	return openAPIResult{StatusCode: resp.StatusCode, Header: resp.Header}, body
}

func TestOpenAPIDocumentIsPublic(t *testing.T) {
	_, srv := openAPITestServer(t)

	resp, body := openAPIDo(t, srv, http.MethodGet, OpenAPIPath, nil)
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "application/json" || !bytes.Equal(body, openAPIDocument) {
		t.Fatalf("GET: HTTP %d, content type %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}

	var doc struct {
		OpenAPI string `json:"openapi"`
	}
	if err := json.Unmarshal(body, &doc); err != nil || !strings.HasPrefix(doc.OpenAPI, "3.") {
		t.Fatalf("openapi %q, err %v", doc.OpenAPI, err)
	}

	resp, body = openAPIDo(t, srv, http.MethodHead, OpenAPIPath, nil)
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "application/json" || len(body) != 0 {
		t.Fatalf("HEAD: HTTP %d, %d body bytes", resp.StatusCode, len(body))
	}
	// Credentials the server would reject elsewhere do not block the document.
	resp, _ = openAPIDo(t, srv, http.MethodGet, OpenAPIPath, http.Header{"Authorization": {"Bearer x"}})
	if resp.StatusCode != 200 {
		t.Fatalf("GET with Authorization: HTTP %d", resp.StatusCode)
	}

	for _, method := range []string{"POST", "PUT", "PATCH", "DELETE"} {
		if resp, _ := openAPIDo(t, srv, method, OpenAPIPath, nil); resp.StatusCode != 405 {
			t.Errorf("%s: HTTP %d, want 405", method, resp.StatusCode)
		}
	}

	for _, path := range []string{OpenAPIPath + "/", "/.well-known/openapi.jsonx", "/.well-known/openapi", "/.well-known/", "/openapi.json", "/api/openapi.json", "/docs"} {
		resp, body := openAPIDo(t, srv, http.MethodGet, path, nil)
		if resp.StatusCode == 200 || bytes.Contains(body, []byte(`"openapi"`)) {
			t.Errorf("GET %s: HTTP %d served the document", path, resp.StatusCode)
		}
	}
}

// servedRoutes lists every fixed route the server dispatches; MCP endpoint
// routes come from the server's own registration table. probe is the
// concrete path used to confirm the server answers the route.
var servedRoutes = []struct {
	method, path, probe string
}{
	{"get", "/healthz", "/healthz"},
	{"get", "/readyz", "/readyz"},
	{"get", OpenAPIPath, OpenAPIPath},
	{"get", "/", ""},
	{"get", "/assets/{path}", ""},
	{"get", "/api", "/api"},
	{"get", "/api/tools", "/api/tools"},
	{"post", "/api/tools/{name}", "/api/tools/gmail_read"},
	{"get", "/api/admin/session", "/api/admin/session"},
	{"get", "/api/admin/catalog", "/api/admin/catalog"},
	{"get", "/api/admin/tokens", "/api/admin/tokens"},
	{"post", "/api/admin/tokens", "/api/admin/tokens"},
	{"patch", "/api/admin/tokens/{id}", "/api/admin/tokens/t1"},
	{"delete", "/api/admin/tokens/{id}", "/api/admin/tokens/t1"},
	{"get", "/api/transfers/{transfer_id}/content", "/api/transfers/00000000-0000-4000-8000-000000000000/content"},
	{"put", "/api/transfers/{transfer_id}/content", "/api/transfers/00000000-0000-4000-8000-000000000000/content"},
	{"put", "/api/transfers/{transfer_id}/chunks/{index}", "/api/transfers/00000000-0000-4000-8000-000000000000/chunks/0"},
	{"post", "/api/transfers/{transfer_id}/complete", "/api/transfers/00000000-0000-4000-8000-000000000000/complete"},
	{"get", "/mcp/transfers/{transfer_id}/content", "/mcp/transfers/00000000-0000-4000-8000-000000000000/content"},
	{"put", "/mcp/transfers/{transfer_id}/content", "/mcp/transfers/00000000-0000-4000-8000-000000000000/content"},
	{"put", "/mcp/transfers/{transfer_id}/chunks/{index}", "/mcp/transfers/00000000-0000-4000-8000-000000000000/chunks/0"},
	{"post", "/mcp/transfers/{transfer_id}/complete", "/mcp/transfers/00000000-0000-4000-8000-000000000000/complete"},
	{"get", "/mcp/transfers/provider/{token}", ""},
	// Served ahead of this handler by cmd/googs.
	{"post", "/.well-known/nebartva/validate", ""},
	{"post", "/.well-known/nebartva/revocations", ""},
}

// Every served route, including each registered MCP endpoint, appears in
// the OpenAPI document, and the document lists nothing else.
func TestOpenAPIDocumentCoversRoutes(t *testing.T) {
	app, srv := openAPITestServer(t)

	var doc struct {
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal(openAPIDocument, &doc); err != nil {
		t.Fatal(err)
	}
	documented := map[string]bool{}

	for path, ops := range doc.Paths {
		for method := range ops {
			documented[method+" "+path] = true
		}
	}

	served := map[string]bool{}
	for _, r := range servedRoutes {
		served[r.method+" "+r.path] = true
		if r.probe == "" {
			continue
		}

		if resp, body := openAPIDo(t, srv, strings.ToUpper(r.method), r.probe, nil); resp.StatusCode == 404 && string(body) == "404 page not found\n" {
			t.Errorf("%s %s is not routed", strings.ToUpper(r.method), r.probe)
		}
	}
	product := regexp.MustCompile(`^/mcp/products/[^/]+`)

	mcpPaths := make([]string, 0, len(app.routes))
	for path := range app.routes {
		mcpPaths = append(mcpPaths, path)
	}

	sort.Strings(mcpPaths)

	if len(mcpPaths) != 4 {
		t.Fatalf("expected 4 MCP routes for one product, got %v", mcpPaths)
	}

	for _, path := range mcpPaths {
		served["post "+product.ReplaceAllString(path, "/mcp/products/{product}")] = true
	}

	for route := range served {
		if !documented[route] {
			t.Errorf("served route %s is missing from openapi.json", route)
		}
	}

	for route := range documented {
		if !served[route] {
			t.Errorf("openapi.json documents %s, which is not served", route)
		}
	}
}
