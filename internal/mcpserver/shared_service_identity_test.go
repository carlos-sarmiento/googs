package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/carlos-sarmiento/nebartva/go/nebartvaresource"
	ft "github.com/carlos-sarmiento/nebartva/pkg/filetransfers"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/nebartva"
	"github.com/carlos-sarmiento/googs/internal/registry"
)

// serviceAuthorityClient builds a real resource-package client over a fake
// Nebartva that answers for agent, allowing or denying every grant ask. A
// handler test uses it to reach the refusal the package itself produces for a
// service identity, instead of a hand-written stand-in for it.
func serviceAuthorityClient(t *testing.T, agent string, granted bool) *nebartva.Client {
	t.Helper()
	principal := core.Principal{AgentID: agent, RuntimeID: "test", SessionFingerprint: "session-" + agent}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		switch r.URL.Path {
		case "/v1/request-authenticate":
			_ = json.NewEncoder(w).Encode(map[string]any{"version": nebartva.AuthenticateVersion, "authenticated": true, "agent_id": agent, "expires_at": time.Now().Add(time.Hour).Unix(), "retry": false, "principal": principal})
		case "/v1/request-authorize":
			if !granted {
				_ = json.NewEncoder(w).Encode(map[string]any{"version": nebartva.AuthorizeVersion, "allowed": false, "expires_at": nil, "reason": "no_matching_grant", "retry": false})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"version": nebartva.AuthorizeVersion, "allowed": true, "grant_id": "g1", "scope": "session", "expires_at": time.Now().Add(time.Hour).Unix(), "retry": false, "principal": principal})
		default:
			t.Errorf("unexpected authority call %s", r.URL.Path)
		}
	}))
	t.Cleanup(srv.Close)

	config, err := nebartvaresource.LoadConfig(map[string]any{
		"authority_url": srv.URL, "service_id": "googs",
		"service_token": "secret-" + strings.Repeat("s", 32), "validation_token": strings.Repeat("v", 32),
	})
	if err != nil {
		t.Fatal(err)
	}

	return nebartva.New(config, nebartvaresource.WithTransport(srv.Client().Transport))
}

// A Nebartva service identity is not an MCP caller. Once Nebartva would allow
// the request, the resource package refuses it as 403 service_identity_http_only,
// and every MCP tool has to answer alike: the shared file tools and a regular
// tool both answer with the HTTP status rather than a failed tool result hidden
// behind a 200, and neither names a grant, because no grant makes MCP right for
// a service identity. When Nebartva holds no grant the ordinary denial passes
// through unchanged, which is the behaviour kept deliberately; it is pinned
// here so no later upgrade can change it quietly.
func TestServiceIdentityRefusedLikeEveryOtherMCPTool(t *testing.T) {
	type uploadInput struct {
		registry.MutationInput
		Target   string `json:"target"`
		UploadID string `json:"upload_id"`
	}
	payload := []byte("data")
	prepare := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"files_prepare_upload","arguments":{"operation":"googs.upload.drive.upload","context":{"arguments":{"account":"personal","request_id":"00112233-4455-4677-8899-aabbccddeeff","target":"folder-a","upload_id":null},"slot":"/upload_id"},"filename":"file.bin","mime_type":"application/octet-stream","size_bytes":%d,"sha256":%q}}}`, len(payload), ft.Digest(payload))
	control := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"drive_list","arguments":{"account":"personal"}}}`

	for _, tc := range []struct {
		name       string
		granted    bool
		code       string
		wantGrant  bool
		wantReason string
	}{
		{"allowed by Nebartva", true, "service_identity_http_only", false, "HTTP API"},
		{"holding no grant", false, "permission_denied", true, "no_matching_grant"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reg := registry.New()
			if err := registry.Add(reg, registry.Descriptor{ID: "drive.list", Name: "drive_list", Product: "drive", Effect: "read"}, func(context.Context, core.Access, registry.AccountInput) (map[string]string, error) {
				t.Error("a refused call reached the provider")
				return map[string]string{}, nil
			}); err != nil {
				t.Fatal(err)
			}
			// The upload descriptor is what makes the shared operation
			// googs.upload.drive.upload exist, so the shared file tool reaches
			// the verifier instead of an unknown-operation error. Its input
			// declares the upload_id slot the operation needs.
			if err := registry.Add(reg, registry.Descriptor{ID: "drive.upload", Name: "drive_upload", Product: "drive", Effect: "write", AcceptsUpload: true, MutatesProvider: true}, func(context.Context, core.Access, uploadInput) (map[string]int, error) {
				t.Error("a refused call reached the provider")
				return map[string]int{}, nil
			}); err != nil {
				t.Fatal(err)
			}

			_, srv := sharedAppWithAuthority(t, reg, sharedStore(t), serviceAuthorityClient(t, "service.scheduler", tc.granted))
			for _, call := range []struct{ what, body string }{{"shared file tool", prepare}, {"regular tool", control}} {
				status, body := post(t, srv, "/mcp", "synthetic-attestation", call.body)

				var reply struct {
					Error struct {
						Code      string `json:"code"`
						Message   string `json:"message"`
						Retryable bool   `json:"retryable"`
					} `json:"error"`
					GrantRequest *json.RawMessage `json:"grant_request"`
					Result       struct {
						IsError bool `json:"isError"`
					} `json:"result"`
				}
				if err := json.Unmarshal(body, &reply); err != nil {
					t.Fatalf("%s: invalid response: %v: %s", call.what, err, body)
				}

				if status != http.StatusForbidden || reply.Error.Code != tc.code || reply.Result.IsError {
					t.Fatalf("%s: HTTP %d %s", call.what, status, body)
				}

				if reply.Error.Retryable {
					t.Fatalf("%s: refusal asked to be retried: %s", call.what, body)
				}

				if !strings.Contains(reply.Error.Message, tc.wantReason) {
					t.Fatalf("%s: message %q does not carry %q", call.what, reply.Error.Message, tc.wantReason)
				}

				if tc.wantGrant && reply.GrantRequest == nil {
					t.Fatalf("%s: a denial without a grant named no grant to request: %s", call.what, body)
				}

				if !tc.wantGrant && reply.GrantRequest != nil {
					t.Fatalf("%s: a 403 %s named a grant to request: %s", call.what, tc.code, body)
				}
			}
		})
	}
}
