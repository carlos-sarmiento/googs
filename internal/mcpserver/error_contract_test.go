package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
)

// Exercise the actual HTTP envelopes rather than checking the internal result:
// clients must retain the outer isError flag when extracting structuredContent.
func TestToolErrorFlagSurvivesProtocolEras(t *testing.T) {
	for _, version := range []string{"", "2025-11-25", modernVersion} {
		for _, tc := range []struct {
			name, code          string
			mutation, preflight bool
			err                 error
		}{
			{name: "provider", code: "not_found", err: core.E("not_found", 404, "resource not found")},
			{name: "quota", code: "quota_exceeded", err: core.E("quota_exceeded", 429, "release completed transfers")},
			{name: "preflight", code: "permission_denied", preflight: true, err: core.E("permission_denied", 403, "missing provider scope")},
			{name: "guarded_write", code: "conflict", mutation: true, err: core.BeforeEffect(core.E("conflict", 409, "resource changed"))},
			{name: "uncertain_write", code: "outcome_unknown", mutation: true, err: core.E("provider_error", 502, "provider operation failed")},
		} {
			t.Run(version+"/"+tc.name, func(t *testing.T) {
				r := registry.New()

				d := registry.Descriptor{ID: "drive.test", Name: "drive_test", Product: "drive", Effect: "read", MutatesProvider: tc.mutation}
				if tc.mutation {
					d.Effect = "write"
				}

				if tc.preflight {
					d.Preflight = func(context.Context, core.Access) error { return tc.err }
				}

				if err := registry.Add(r, d, func(context.Context, core.Access, registry.MutationInput) (map[string]bool, error) {
					return nil, tc.err
				}); err != nil {
					t.Fatal(err)
				}
				srv, _ := testServer(t, r)

				params := map[string]any{"name": "drive_test", "arguments": map[string]any{"account": "personal", "request_id": "10000000-0000-4000-8000-000000000001"}}
				if version == modernVersion {
					params["_meta"] = map[string]any{"io.modelcontextprotocol/protocolVersion": version, "io.modelcontextprotocol/clientCapabilities": map[string]any{}, "io.modelcontextprotocol/clientInfo": map[string]any{"name": "error-contract", "version": "test"}}
				}
				body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": params})
				req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/mcp", bytes.NewReader(body))
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Accept", "application/json, text/event-stream")
				req.Header.Set("Nebartva-Request", "session")

				if version != "" {
					req.Header.Set("MCP-Protocol-Version", version)
				}

				if version == modernVersion {
					req.Header.Set("Mcp-Method", "tools/call")
					req.Header.Set("Mcp-Name", "drive_test")
				}

				resp, err := srv.Client().Do(req)
				if err != nil {
					t.Fatal(err)
				}
				defer resp.Body.Close()

				raw, err := io.ReadAll(resp.Body)
				if err != nil {
					t.Fatal(err)
				}

				if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
					for _, line := range bytes.Split(raw, []byte("\n")) {
						if bytes.HasPrefix(line, []byte("data: ")) {
							raw = bytes.TrimPrefix(line, []byte("data: "))
							break
						}
					}
				}

				var envelope struct {
					Error  json.RawMessage `json:"error"`
					Result struct {
						IsError bool       `json:"isError"`
						Content core.Error `json:"structuredContent"`
					} `json:"result"`
				}
				if err := json.Unmarshal(raw, &envelope); err != nil {
					t.Fatalf("invalid envelope: %s: %v", raw, err)
				}

				if resp.StatusCode != 200 || envelope.Error != nil || !envelope.Result.IsError || envelope.Result.Content.Code != tc.code {
					t.Fatalf("tool failure lost error envelope (HTTP %d): %s", resp.StatusCode, raw)
				}
			})
		}
	}
}
