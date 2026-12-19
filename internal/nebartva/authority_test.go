package nebartva

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/carlos-sarmiento/googs/internal/core"
)

func TestExactBindingAndVerifiedRelayPrincipal(t *testing.T) {
	body := []byte(`{"query":"private"}`)
	r := httptest.NewRequestWithContext(context.Background(), "POST", "http://service/mcp?x=%2F", strings.NewReader(string(body)))
	r.RequestURI = "/mcp?x=%2F"
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Nebartva-Request", "opaque-relayed-attestation")
	r.Header.Set("Idempotency-Key", "request-1")
	sum := sha256.Sum256(body)

	obs, err := ObserveBytes(r, body)
	if err != nil {
		t.Fatal(err)
	}
	productCap := ProductCapability("prod", core.Account{Subject: "123"}, "photos", "read")

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		if q.URL.Path != "/v1/request-authorize" || q.Header.Get("Authorization") != "Bearer secret-"+strings.Repeat("s", 32) {
			t.Error("incorrect authority request")
		}

		var p struct {
			Observed   Observed       `json:"observed_request"`
			Capability map[string]any `json:"capability"`
			Include    bool           `json:"include_principal"`
		}
		if decodeErr := json.NewDecoder(q.Body).Decode(&p); decodeErr != nil {
			t.Fatal(decodeErr)
		}

		if p.Observed.PathQuery != "/mcp?x=%2F" || p.Observed.BodySHA256 != base64.RawURLEncoding.EncodeToString(sum[:]) || p.Observed.IdempotencyKey != "request-1" || !p.Include || p.Capability["payload"].(map[string]any)["account_id"] != "google:123" || p.Capability["scope"] != "session" || p.Capability["allow_agent_fallback"] != nil {
			t.Errorf("binding mismatch: %+v", p)
		}

		json.NewEncoder(w).Encode(map[string]any{"version": AuthorizeVersion, "allowed": true, "retry": false, "expires_at": time.Now().Add(time.Hour).Unix(), "grant_id": "g1", "scope": "session", "principal": core.Principal{AgentID: "relay.laptop", RuntimeID: "test", SessionFingerprint: "verified"}})
	}))
	defer srv.Close()
	client := testClient(t, srv)

	d, err := client.Check(context.Background(), r, obs, &productCap)
	if err != nil || d.Principal.SessionFingerprint != "verified" {
		t.Fatalf("decision: %+v %v", d, err)
	}
}

func TestMalformedAndDeniedDecisionsFailClosed(t *testing.T) {
	good := map[string]any{"version": AuthorizeVersion, "allowed": true, "retry": false, "expires_at": time.Now().Add(time.Hour).Unix(), "grant_id": "g1", "scope": "agent", "principal": core.Principal{AgentID: "agent", RuntimeID: "test", SessionFingerprint: "session"}}

	for _, field := range []string{"version", "allowed", "retry", "expires_at", "grant_id", "scope", "principal"} {
		t.Run("missing_"+field, func(t *testing.T) {
			p := map[string]any{}

			for k, v := range good {
				if k != field {
					p[k] = v
				}
			}

			testDecisionDenied(t, p)
		})
	}

	for _, change := range []struct {
		k string
		v any
	}{{"allowed", false}, {"retry", true}, {"expires_at", 1}, {"expires_at", 1.5}, {"grant_id", ""}, {"principal", map[string]string{"agent_id": "bad"}}, {"reason", "denied"}, {"scope", "world"}} {
		p := map[string]any{}
		for k, v := range good {
			p[k] = v
		}
		p[change.k] = change.v
		testDecisionDenied(t, p)
	}
}

func testDecisionDenied(t *testing.T, p any) {
	t.Helper()

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { json.NewEncoder(w).Encode(p) }))
	defer srv.Close()
	c := testClient(t, srv)
	r := httptest.NewRequestWithContext(context.Background(), "POST", "/mcp", nil)
	r.Header.Set("Nebartva-Request", "token")
	obs, _ := ObserveBytes(r, nil)

	productCap := ProductCapability("prod", core.Account{Subject: "123"}, "photos", "read")
	if _, err := c.Check(context.Background(), r, obs, &productCap); err == nil {
		t.Fatalf("accepted malformed decision: %+v", p)
	}
}

func TestDuplicateSemanticHeaders(t *testing.T) {
	r := httptest.NewRequestWithContext(context.Background(), "POST", "/mcp", nil)
	r.Header.Add("Content-Type", "application/json")
	r.Header.Add("Content-Type", "text/plain")

	if _, err := ObserveBytes(r, nil); err == nil {
		t.Fatal("accepted duplicate header")
	}
}

// A replayed attestation, answered as a repeated allow (retry true) on a
// grant check or as replay_detected on an identity check, is an
// unauthenticated 401, not an outage: only a freshly signed request can
// succeed.
func TestReplayIsUnauthenticated(t *testing.T) {
	productCap := ProductCapability("prod", core.Account{Subject: "123"}, "photos", "read")

	principal := core.Principal{AgentID: "agent", RuntimeID: "test", SessionFingerprint: "session"}
	for _, tc := range []struct {
		name   string
		answer map[string]any
		cap    *Capability
	}{
		{"replayed allow", map[string]any{"version": AuthorizeVersion, "allowed": true, "retry": true, "expires_at": time.Now().Add(time.Hour).Unix(), "grant_id": "g1", "scope": "agent", "principal": principal}, &productCap},
		{"replayed authentication", map[string]any{"version": AuthenticateVersion, "authenticated": false, "reason": "replay_detected", "retry": false}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { json.NewEncoder(w).Encode(tc.answer) }))
			defer srv.Close()
			r := httptest.NewRequestWithContext(context.Background(), "POST", "/mcp", nil)
			r.Header.Set("Nebartva-Request", "token")
			obs, _ := ObserveBytes(r, nil)
			_, err := testClient(t, srv).Check(context.Background(), r, obs, tc.cap)

			public := core.PublicError(err)
			if public.Status != 401 || public.Code != "unauthenticated" || public.Retryable || !strings.Contains(public.Message, "already used") {
				t.Fatalf("got %+v, want a non-retryable 401 unauthenticated replay (%v)", public, err)
			}
		})
	}
}

// A denial maps to permission_denied (403) with the authority's reason, and
// an outage or a non-200 answer to authority_unavailable (503).
func TestDenialAndOutageStatuses(t *testing.T) {
	productCap := ProductCapability("prod", core.Account{Subject: "123"}, "photos", "read")

	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   int
	}{
		{"denied", 200, `{"version":"` + AuthorizeVersion + `","allowed":false,"reason":"no_matching_grant","expires_at":null,"retry":false}`, 403},
		{"non-200", 500, `{}`, 503},
		{"redirect", 302, ``, 503},
		{"duplicate member", 200, `{"version":"` + AuthorizeVersion + `","allowed":false,"allowed":true,"expires_at":null,"retry":false}`, 503},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			r := httptest.NewRequestWithContext(context.Background(), "POST", "/mcp", nil)
			r.Header.Set("Nebartva-Request", "token")
			obs, _ := ObserveBytes(r, nil)
			_, err := testClient(t, srv).Check(context.Background(), r, obs, &productCap)

			public := core.PublicError(err)
			if public.Status != tc.want {
				t.Fatalf("status %d, want %d (%v)", public.Status, tc.want, err)
			}

			if tc.want == 403 && !strings.Contains(public.Message, "no_matching_grant") {
				t.Fatalf("denial lost the authority reason: %q", public.Message)
			}
		})
	}
	r := httptest.NewRequestWithContext(context.Background(), "POST", "/mcp", nil)
	obs, _ := ObserveBytes(r, nil)

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("authority called without an attestation") }))
	defer srv.Close()

	if _, err := testClient(t, srv).Check(context.Background(), r, obs, &productCap); core.PublicError(err).Status != 401 {
		t.Fatalf("missing attestation: %v", err)
	}
}

// Service identities are refused on every MCP route, not only the default
// /mcp: Googs also serves /mcp/read and the per-product endpoints, and it
// asks the authority by hand, so Check must name the request's own route in
// the discovery options. The file-transfer routes under /mcp/transfers/ are
// the HTTP API rather than MCP, so a service identity still uses them.
func TestServiceIdentityRefusedOnEveryMCPRoute(t *testing.T) {
	service := core.Principal{AgentID: "service.scheduler", RuntimeID: "test", SessionFingerprint: "session"}
	capability := ProductCapability("prod", core.Account{Subject: "123"}, "photos", "read")
	authority := func(w http.ResponseWriter, req *http.Request, principal core.Principal, authorize bool) {
		if authorize && req.URL.Path != "/v1/request-authorize" || !authorize && req.URL.Path != "/v1/request-authenticate" {
			t.Errorf("unexpected authority call %s", req.URL.Path)
		}

		if authorize {
			json.NewEncoder(w).Encode(map[string]any{"version": AuthorizeVersion, "allowed": true, "retry": false, "expires_at": time.Now().Add(time.Hour).Unix(), "grant_id": "g1", "scope": "session", "principal": principal})
			return
		}

		json.NewEncoder(w).Encode(map[string]any{"version": AuthenticateVersion, "authenticated": true, "agent_id": principal.AgentID, "expires_at": time.Now().Add(time.Hour).Unix(), "retry": false, "principal": principal})
	}

	check := func(t *testing.T, path string, capability *Capability, principal core.Principal) (*core.Error, error) {
		t.Helper()

		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			authority(w, req, principal, capability != nil)
		}))
		defer srv.Close()
		r := httptest.NewRequestWithContext(context.Background(), "POST", path, nil)
		r.RequestURI = path
		r.Header.Set("Nebartva-Request", "token")

		observed, err := ObserveBytes(r, nil)
		if err != nil {
			t.Fatal(err)
		}
		_, err = testClient(t, srv).Check(context.Background(), r, observed, capability)

		return core.PublicError(err), err
	}
	for _, path := range []string{"/mcp", "/mcp/read", "/mcp/products/photos", "/mcp/products/photos/read"} {
		for _, asked := range []struct {
			name       string
			capability *Capability
		}{{"identity only", nil}, {"with a capability", &capability}} {
			t.Run(path+" "+asked.name, func(t *testing.T) {
				public, err := check(t, path, asked.capability, service)
				if err == nil || public.Status != 403 || public.Code != "service_identity_http_only" || public.Retryable {
					t.Fatalf("want a non-retryable 403 service_identity_http_only, got %+v (%v)", public, err)
				}
			})
		}
	}
	// The file-transfer API is not MCP, so a service identity keeps using it.
	if public, err := check(t, "/mcp/transfers/upload/abc", &capability, service); err != nil {
		t.Fatalf("service identity denied on the file-transfer API: %+v (%v)", public, err)
	}
	// An ordinary agent is unaffected on the same non-default routes.
	agent := core.Principal{AgentID: "agent-1", RuntimeID: "test", SessionFingerprint: "session"}
	for _, path := range []string{"/mcp", "/mcp/read", "/mcp/products/photos/read"} {
		if public, err := check(t, path, &capability, agent); err != nil {
			t.Fatalf("%s: agent denied: %+v (%v)", path, public, err)
		}
	}

	for path, want := range map[string]string{
		"/mcp": "/mcp", "/mcp/read": "/mcp/read", "/mcp/products/photos": "/mcp/products/photos",
		"/mcp/products/photos/read": "/mcp/products/photos/read", "/mcp/transfers/upload/abc": "",
		"/mcp/transfers": "", "/mcp/products/": "", "/mcp/products/photos/write": "", "/api/files": "", "/mcpp": "",
	} {
		if got := mcpRoute(path); got != want {
			t.Errorf("mcpRoute(%q) = %q, want %q", path, got, want)
		}
	}
}
