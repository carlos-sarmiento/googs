package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/carlos-sarmiento/nebartva/go/nebartvaresource"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/nebartva"
)

func TestNebartvaCallbackRoutes(t *testing.T) {
	token := strings.Repeat("s", 32)
	validation := `{"agent_id":"agent-1","session_fingerprint":"session","type":"googs.photos.read","payload":{"resource":"googs","profile":"home","account_id":"google:123"},"requested":{"scope":"session","standing":false,"ttl_seconds":300}}`
	revocation := `{"grant_id":"grant-1","revoked_at":"2026-11-05T12:00:00Z","reason":"released"}`
	config, err := nebartvaresource.LoadConfig(map[string]any{"authority_url": "https://nebartva.example.test", "service_id": "googs", "service_token": strings.Repeat("t", 32), "validation_token": token})
	if err != nil {
		t.Fatal(err)
	}
	callback := nebartvaresource.ValidationHandler(config, nebartva.ValidationPolicy("home", map[string]core.Account{"personal": {Subject: "123"}}, map[string]bool{"googs.photos.read": true}))
	app := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusTeapot) })
	srv := httptest.NewServer(routes(callback, nebartvaresource.RevocationHandler(config, nil), app))
	t.Cleanup(srv.Close)
	for _, tc := range []struct {
		name, method, path, body, auth string
		code                           int
		valid                          bool
	}{
		{"well-known validate", http.MethodPost, "/.well-known/nebartva/validate", validation, "Bearer " + token, 200, true},
		{"retired legacy validate reaches app", http.MethodPost, "/mcp/grants/validate", validation, "Bearer " + token, http.StatusTeapot, false},
		{"well-known validate missing bearer", http.MethodPost, "/.well-known/nebartva/validate", validation, "", 401, false},
		{"well-known validate wrong bearer", http.MethodPost, "/.well-known/nebartva/validate", validation, "Bearer wrong", 401, false},
		{"well-known validate get", http.MethodGet, "/.well-known/nebartva/validate", "", "Bearer " + token, 405, false},
		{"revocation", http.MethodPost, "/.well-known/nebartva/revocations", revocation, "Bearer " + token, 204, false},
		{"revocation unix seconds", http.MethodPost, "/.well-known/nebartva/revocations", `{"grant_id":"grant-1","revoked_at":1762344000,"reason":"released"}`, "Bearer " + token, 204, false},
		{"revocation missing bearer", http.MethodPost, "/.well-known/nebartva/revocations", revocation, "", 401, false},
		{"revocation wrong bearer", http.MethodPost, "/.well-known/nebartva/revocations", revocation, "Bearer wrong", 401, false},
		{"revocation get", http.MethodGet, "/.well-known/nebartva/revocations", "", "Bearer " + token, 405, false},
		{"revocation malformed", http.MethodPost, "/.well-known/nebartva/revocations", "{", "Bearer " + token, 400, false},
		{"other well-known path reaches app", http.MethodPost, "/.well-known/nebartva/other", revocation, "Bearer " + token, http.StatusTeapot, false},
		{"trailing slash reaches app", http.MethodPost, "/.well-known/nebartva/validate/", validation, "Bearer " + token, http.StatusTeapot, false},
		{"mcp reaches app", http.MethodPost, "/mcp", "{}", "", http.StatusTeapot, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequestWithContext(t.Context(), tc.method, srv.URL+tc.path, strings.NewReader(tc.body))
			if err != nil {
				t.Fatal(err)
			}
			if tc.auth != "" {
				req.Header.Set("Authorization", tc.auth)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != tc.code {
				t.Fatalf("HTTP %d, want %d", resp.StatusCode, tc.code)
			}
			if tc.code == 200 {
				var reply struct {
					Valid bool `json:"valid"`
				}
				if err := json.NewDecoder(resp.Body).Decode(&reply); err != nil || reply.Valid != tc.valid {
					t.Fatal(reply, err)
				}
			}
		})
	}
}
