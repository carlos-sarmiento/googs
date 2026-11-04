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
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		if q.URL.Path != "/v1/request-authorize" || q.Header.Get("Authorization") != "Bearer secret" {
			t.Error("incorrect authority request")
		}
		var p struct {
			Observed   Observed   `json:"observed_request"`
			Capability Capability `json:"capability"`
			Include    bool       `json:"include_principal"`
		}
		if err := json.NewDecoder(q.Body).Decode(&p); err != nil {
			t.Fatal(err)
		}
		if p.Observed.PathQuery != "/mcp?x=%2F" || p.Observed.BodySHA256 != base64.RawURLEncoding.EncodeToString(sum[:]) || p.Observed.IdempotencyKey != "request-1" || !p.Include || p.Capability.Payload["account_id"] != "google:123" {
			t.Errorf("binding mismatch: %+v", p)
		}
		json.NewEncoder(w).Encode(map[string]any{"version": AuthorizeVersion, "allowed": true, "retry": false, "expires_at": time.Now().Add(time.Hour).Unix(), "grant_id": "g1", "principal": core.Principal{AgentID: "relay.laptop", RuntimeID: "test", SessionFingerprint: "verified"}})
	}))
	defer srv.Close()
	client, err := New(srv.URL, "secret", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	d, err := client.Check(context.Background(), r, obs, &cap)
	if err != nil || d.Principal.SessionFingerprint != "verified" {
		t.Fatalf("decision: %+v %v", d, err)
	}
}
func TestMalformedAndDeniedDecisionsFailClosed(t *testing.T) {
	good := map[string]any{"version": AuthorizeVersion, "allowed": true, "retry": false, "expires_at": time.Now().Add(time.Hour).Unix(), "grant_id": "g1", "principal": core.Principal{AgentID: "agent", RuntimeID: "test", SessionFingerprint: "session"}}
	for _, field := range []string{"version", "allowed", "retry", "expires_at", "grant_id", "principal"} {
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
	}{{"allowed", false}, {"retry", true}, {"expires_at", 1}, {"expires_at", 1.5}, {"grant_id", ""}, {"principal", map[string]string{"agent_id": "bad"}}, {"reason", "denied"}} {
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
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { json.NewEncoder(w).Encode(p) }))
	defer srv.Close()
	c, _ := New(srv.URL, "token", time.Second)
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
