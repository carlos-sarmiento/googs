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
	r := httptest.NewRequest("POST", "http://service/mcp?x=%2F", strings.NewReader(string(body)))
	r.RequestURI = "/mcp?x=%2F"
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Nebartva-Request", "opaque-relayed-attestation")
	r.Header.Set("Idempotency-Key", "request-1")
	sum := sha256.Sum256(body)
	obs, err := ObserveBytes(r, body)
	if err != nil {
		t.Fatal(err)
	}
	cap := ProductCapability("prod", core.Account{Subject: "123"}, "photos", "read")
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		if q.URL.Path != "/v1/request-authorize" || q.Header.Get("Authorization") != "Bearer secret-"+strings.Repeat("s", 32) {
			t.Error("incorrect authority request")
		}
		var p struct {
			Observed   Observed       `json:"observed_request"`
			Capability map[string]any `json:"capability"`
			Include    bool           `json:"include_principal"`
		}
		if err := json.NewDecoder(q.Body).Decode(&p); err != nil {
			t.Fatal(err)
		}
		if p.Observed.PathQuery != "/mcp?x=%2F" || p.Observed.BodySHA256 != base64.RawURLEncoding.EncodeToString(sum[:]) || p.Observed.IdempotencyKey != "request-1" || !p.Include || p.Capability["payload"].(map[string]any)["account_id"] != "google:123" || p.Capability["scope"] != "session" || p.Capability["allow_agent_fallback"] != nil {
			t.Errorf("binding mismatch: %+v", p)
		}
		json.NewEncoder(w).Encode(map[string]any{"version": AuthorizeVersion, "allowed": true, "retry": false, "expires_at": time.Now().Add(time.Hour).Unix(), "grant_id": "g1", "scope": "session", "principal": core.Principal{AgentID: "relay.laptop", RuntimeID: "test", SessionFingerprint: "verified"}})
	}))
	defer srv.Close()
	client := testClient(t, srv)
	d, err := client.Check(context.Background(), r, obs, &cap)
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
	r := httptest.NewRequest("POST", "/mcp", nil)
	r.Header.Set("Nebartva-Request", "token")
	obs, _ := ObserveBytes(r, nil)
	cap := ProductCapability("prod", core.Account{Subject: "123"}, "photos", "read")
	if _, err := c.Check(context.Background(), r, obs, &cap); err == nil {
		t.Fatalf("accepted malformed decision: %+v", p)
	}
}
func TestDuplicateSemanticHeaders(t *testing.T) {
	r := httptest.NewRequest("POST", "/mcp", nil)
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
	cap := ProductCapability("prod", core.Account{Subject: "123"}, "photos", "read")
	principal := core.Principal{AgentID: "agent", RuntimeID: "test", SessionFingerprint: "session"}
	for _, tc := range []struct {
		name   string
		answer map[string]any
		cap    *Capability
	}{
		{"replayed allow", map[string]any{"version": AuthorizeVersion, "allowed": true, "retry": true, "expires_at": time.Now().Add(time.Hour).Unix(), "grant_id": "g1", "scope": "agent", "principal": principal}, &cap},
		{"replayed authentication", map[string]any{"version": AuthenticateVersion, "authenticated": false, "reason": "replay_detected", "retry": false}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { json.NewEncoder(w).Encode(tc.answer) }))
			defer srv.Close()
			r := httptest.NewRequest("POST", "/mcp", nil)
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
	cap := ProductCapability("prod", core.Account{Subject: "123"}, "photos", "read")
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
			r := httptest.NewRequest("POST", "/mcp", nil)
			r.Header.Set("Nebartva-Request", "token")
			obs, _ := ObserveBytes(r, nil)
			_, err := testClient(t, srv).Check(context.Background(), r, obs, &cap)
			public := core.PublicError(err)
			if public.Status != tc.want {
				t.Fatalf("status %d, want %d (%v)", public.Status, tc.want, err)
			}
			if tc.want == 403 && !strings.Contains(public.Message, "no_matching_grant") {
				t.Fatalf("denial lost the authority reason: %q", public.Message)
			}
		})
	}
	r := httptest.NewRequest("POST", "/mcp", nil)
	obs, _ := ObserveBytes(r, nil)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("authority called without an attestation") }))
	defer srv.Close()
	if _, err := testClient(t, srv).Check(context.Background(), r, obs, &cap); core.PublicError(err).Status != 401 {
		t.Fatalf("missing attestation: %v", err)
	}
}
