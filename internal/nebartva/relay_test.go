package nebartva

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/carlos-sarmiento/googs/internal/core"
)

// relayedVector is the synthetic relayed-attestation vector from Nebartva's
// pkg/nebartvamint/testdata/vectors.json.
func relayedVector(t *testing.T) string {
	t.Helper()

	token, err := os.ReadFile("testdata/relayed-attestation.jws")
	if err != nil {
		t.Fatal(err)
	}

	return string(token)
}

// relayAuthority answers as Nebartva does with include_principal, after
// checking the attestation arrived exactly as the caller sent it.
func relayAuthority(t *testing.T, want string, principal any) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)

		var in struct {
			Attestation string `json:"request_attestation"`
			Include     bool   `json:"include_principal"`
		}
		if err := json.Unmarshal(raw, &in); err != nil || in.Attestation != want || !in.Include {
			t.Errorf("authority received attestation %d bytes, include_principal %v", len(in.Attestation), in.Include)
		}
		expires := time.Now().Add(time.Hour).Unix()
		answer := map[string]any{"version": AuthorizeVersion, "allowed": true, "retry": false, "expires_at": expires, "grant_id": "g1", "scope": "session", "principal": principal}

		if r.URL.Path == "/v1/request-authenticate" {
			agent := ""
			if p, ok := principal.(core.Principal); ok {
				agent = p.AgentID
			}
			answer = map[string]any{"version": AuthenticateVersion, "authenticated": true, "retry": false, "expires_at": expires, "agent_id": agent, "principal": principal}
		}

		json.NewEncoder(w).Encode(answer)
	}))
	t.Cleanup(srv.Close)

	return srv
}

func relayCheck(t *testing.T, authority *httptest.Server, attestation string, capability *Capability) (Decision, error) {
	t.Helper()
	client := testClient(t, authority)
	r := httptest.NewRequestWithContext(context.Background(), "POST", "/mcp", strings.NewReader("{}"))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Nebartva-Request", attestation)

	observed, err := ObserveBytes(r, []byte("{}"))
	if err != nil {
		t.Fatal(err)
	}

	return client.Check(context.Background(), r, observed, capability)
}

func TestRelayedAttestationPassesThroughAndIdentityComesFromPrincipal(t *testing.T) {
	token := relayedVector(t)
	capability := ProductCapability("prod", core.Account{Subject: "123"}, "photos", "read")

	longID := strings.Repeat("a", 63) + "." + strings.Repeat("b", 64)
	for _, principal := range []core.Principal{
		{AgentID: "agent-1", RuntimeID: "runtime-1", SessionFingerprint: "inbound-session", RelayID: "relay-1"},
		{AgentID: "relay.laptop", RuntimeID: "ilekun", SessionFingerprint: "token-session"},
		{AgentID: "relay.gateway", RuntimeID: "ilekun", SessionFingerprint: "gateway-session"},
		{AgentID: longID, RuntimeID: "ilekun", SessionFingerprint: "long-session"},
	} {
		srv := relayAuthority(t, token, principal)
		for _, c := range []*Capability{nil, &capability} {
			d, err := relayCheck(t, srv, token, c)
			if err != nil || d.Principal != principal {
				t.Fatalf("%s (capability %v): %+v %v", principal.AgentID, c != nil, d, err)
			}
		}
	}
}

func TestMissingOrMalformedPrincipalFailsClosed(t *testing.T) {
	token := relayedVector(t)
	capability := ProductCapability("prod", core.Account{Subject: "123"}, "photos", "read")

	for _, principal := range []any{
		nil,
		map[string]string{"agent_id": "agent-1", "runtime_id": "runtime-1"},
		core.Principal{AgentID: "Agent-1", RuntimeID: "runtime-1", SessionFingerprint: "s"},
		core.Principal{AgentID: strings.Repeat("a", 64) + "." + strings.Repeat("b", 64), RuntimeID: "ilekun", SessionFingerprint: "s"},
		core.Principal{AgentID: "relay.gateway.extra", RuntimeID: "ilekun", SessionFingerprint: "s"},
	} {
		srv := relayAuthority(t, token, principal)
		for _, c := range []*Capability{nil, &capability} {
			if _, err := relayCheck(t, srv, token, c); core.PublicError(err).Status != 503 {
				t.Fatalf("principal %+v (capability %v): %v, want 503", principal, c != nil, err)
			}
		}
	}
}

func TestAttestationHeaderUpTo32KiB(t *testing.T) {
	principal := core.Principal{AgentID: "relay.laptop", RuntimeID: "ilekun", SessionFingerprint: "s"}
	large := strings.Repeat("a", 32<<10)

	srv := relayAuthority(t, large, principal)
	if _, err := relayCheck(t, srv, large, nil); err != nil {
		t.Fatalf("32 KiB attestation: %v", err)
	}

	if _, err := relayCheck(t, srv, large+"a", nil); core.PublicError(err).Status != 401 {
		t.Fatalf("oversized attestation: %v", err)
	}
}
