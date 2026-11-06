package nebartva

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/carlos-sarmiento/googs/internal/core"
)

func TestGrantCallbackExactSessionAccountPolicy(t *testing.T) {
	token := strings.Repeat("s", 32)
	valid := `{"agent_id":"relay.laptop","session_fingerprint":"session","type":"googs.photos.read","payload":{"resource":"googs","profile":"home","account_id":"google:123"},"requested":{"scope":"session","standing":false,"ttl_seconds":300}}`
	h := GrantCallback(token, "home", map[string]core.Account{"personal": {Subject: "123"}}, map[string]bool{"googs.photos.read": true})
	for _, tc := range []struct {
		name, body, auth string
		code             int
		allowed          bool
	}{
		{"valid", valid, "Bearer " + token, 200, true},
		{"legacy capability", strings.Replace(valid, "googs.photos.read", "gog.photos.read", 1), "Bearer " + token, 200, false},
		{"legacy resource", strings.Replace(valid, `"resource":"googs"`, `"resource":"gog"`, 1), "Bearer " + token, 200, false},
		{"wrong token", valid, "Bearer other", 401, false},
		{"wrong account", strings.Replace(valid, "google:123", "google:456", 1), "Bearer " + token, 200, false},
		{"standing", strings.Replace(valid, `"standing":false`, `"standing":true`, 1), "Bearer " + token, 200, false},
		{"agent grant", strings.Replace(valid, `"scope":"session"`, `"scope":"agent"`, 1), "Bearer " + token, 200, false},
		{"unbounded TTL", strings.Replace(valid, `"ttl_seconds":300`, `"ttl_seconds":259201`, 1), "Bearer " + token, 200, false},
		{"different product", strings.Replace(valid, "googs.photos.read", "googs.gmail.read", 1), "Bearer " + token, 200, false},
		{"longest issuer agent ID", strings.Replace(valid, "relay.laptop", strings.Repeat("a", 63)+"."+strings.Repeat("b", 64), 1), "Bearer " + token, 200, true},
		{"ordinary agent ID", strings.Replace(valid, "relay.laptop", "agent-1", 1), "Bearer " + token, 200, true},
		{"overlong issuer agent ID", strings.Replace(valid, "relay.laptop", strings.Repeat("a", 64)+"."+strings.Repeat("b", 64), 1), "Bearer " + token, 200, false},
		{"duplicate field", strings.Replace(valid, `"standing":false`, `"standing":true,"standing":false`, 1), "Bearer " + token, 200, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/mcp/grants/validate", strings.NewReader(tc.body))
			r.Header.Set("Authorization", tc.auth)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != tc.code {
				t.Fatal(w.Code, w.Body.String())
			}
			if tc.code == 200 {
				var reply struct {
					Valid bool `json:"valid"`
				}
				if err := json.Unmarshal(w.Body.Bytes(), &reply); err != nil || reply.Valid != tc.allowed {
					t.Fatal(reply, err)
				}
			}
		})
	}
	r := httptest.NewRequest(http.MethodPost, "/mcp/grants/validate", strings.NewReader(valid))
	r.Header.Add("Authorization", "Bearer "+token)
	r.Header.Add("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 401 {
		t.Fatal("duplicate credentials accepted")
	}
}
func TestGrantCallbackCannotUseEmptySecret(t *testing.T) {
	h := GrantCallback("", "home", nil, nil)
	r := httptest.NewRequest(http.MethodPost, "/mcp/grants/validate", strings.NewReader("{}"))
	r.Header.Set("Authorization", "Bearer ")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 401 {
		t.Fatal("empty configured token accepted")
	}
}
