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
			r := httptest.NewRequest(http.MethodPost, "/.well-known/nebartva/validate", strings.NewReader(tc.body))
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
	r := httptest.NewRequest(http.MethodPost, "/.well-known/nebartva/validate", strings.NewReader(valid))
	r.Header.Add("Authorization", "Bearer "+token)
	r.Header.Add("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 401 {
		t.Fatal("duplicate credentials accepted")
	}
}

// nebartvaRejectionCodes are the only rejection codes Nebartva's service client
// accepts; any other code makes it treat the callback as unavailable.
var nebartvaRejectionCodes = map[string]bool{"request_invalid": true, "scope_unsupported": true, "standing_unsupported": true, "capability_invalid": true, "ttl_out_of_range": true}

// nebartvaMaxFiniteTTLSeconds mirrors Nebartva's domain.MaxFiniteTTLSeconds,
// the ceiling it enforces on max_ttl_seconds.
const nebartvaMaxFiniteTTLSeconds = 365 * 24 * 60 * 60

func TestGrantCallbackRejectionCodesAreNebartvaCompatible(t *testing.T) {
	token := strings.Repeat("s", 32)
	valid := `{"agent_id":"relay.laptop","session_fingerprint":"session","type":"googs.photos.read","payload":{"resource":"googs","profile":"home","account_id":"google:123"},"requested":{"scope":"session","standing":false,"ttl_seconds":300}}`
	h := GrantCallback(token, "home", map[string]core.Account{"personal": {Subject: "123"}}, map[string]bool{"googs.photos.read": true})
	for _, tc := range []struct {
		name, body, code string
		maxTTL           int64
	}{
		{"malformed JSON", `{`, "request_invalid", 0},
		{"empty body", ``, "request_invalid", 0},
		{"trailing content", valid + `{}`, "request_invalid", 0},
		{"unknown field", strings.Replace(valid, `"type"`, `"extra":1,"type"`, 1), "request_invalid", 0},
		{"duplicate field", strings.Replace(valid, `"standing":false`, `"standing":true,"standing":false`, 1), "request_invalid", 0},
		{"wrong field type", strings.Replace(valid, `"ttl_seconds":300`, `"ttl_seconds":"300"`, 1), "request_invalid", 0},
		{"fractional TTL", strings.Replace(valid, `"ttl_seconds":300`, `"ttl_seconds":300.5`, 1), "request_invalid", 0},
		{"invalid agent ID", strings.Replace(valid, "relay.laptop", "Bad Agent", 1), "request_invalid", 0},
		{"missing session", strings.Replace(valid, `"session_fingerprint":"session"`, `"session_fingerprint":""`, 1), "request_invalid", 0},
		{"missing standing", strings.Replace(valid, `"standing":false,`, ``, 1), "request_invalid", 0},
		{"unknown capability", strings.Replace(valid, "googs.photos.read", "googs.gmail.read", 1), "capability_invalid", 0},
		{"legacy capability", strings.Replace(valid, "googs.photos.read", "gog.photos.read", 1), "capability_invalid", 0},
		{"wrong resource", strings.Replace(valid, `"resource":"googs"`, `"resource":"gog"`, 1), "capability_invalid", 0},
		{"wrong profile", strings.Replace(valid, `"profile":"home"`, `"profile":"work"`, 1), "capability_invalid", 0},
		{"unknown account", strings.Replace(valid, "google:123", "google:456", 1), "capability_invalid", 0},
		{"missing payload", strings.Replace(valid, `"payload":{"resource":"googs","profile":"home","account_id":"google:123"},`, ``, 1), "capability_invalid", 0},
		{"agent scope", strings.Replace(valid, `"scope":"session"`, `"scope":"agent"`, 1), "scope_unsupported", 0},
		{"missing scope", strings.Replace(valid, `"scope":"session",`, ``, 1), "scope_unsupported", 0},
		{"standing session", strings.Replace(valid, `"standing":false`, `"standing":true`, 1), "standing_unsupported", 0},
		{"standing agent", strings.Replace(strings.Replace(valid, `"scope":"session"`, `"scope":"agent"`, 1), `"standing":false,"ttl_seconds":300`, `"standing":true`, 1), "standing_unsupported", 0},
		{"missing TTL", strings.Replace(valid, `,"ttl_seconds":300`, ``, 1), "ttl_out_of_range", 259200},
		{"zero TTL", strings.Replace(valid, `"ttl_seconds":300`, `"ttl_seconds":0`, 1), "ttl_out_of_range", 259200},
		{"negative TTL", strings.Replace(valid, `"ttl_seconds":300`, `"ttl_seconds":-1`, 1), "ttl_out_of_range", 259200},
		{"short TTL", strings.Replace(valid, `"ttl_seconds":300`, `"ttl_seconds":299`, 1), "ttl_out_of_range", 259200},
		{"long TTL", strings.Replace(valid, `"ttl_seconds":300`, `"ttl_seconds":259201`, 1), "ttl_out_of_range", 259200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/.well-known/nebartva/validate", strings.NewReader(tc.body))
			r.Header.Set("Authorization", "Bearer "+token)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != 200 || w.Header().Get("Content-Type") != "application/json" {
				t.Fatal(w.Code, w.Header(), w.Body.String())
			}
			var reply map[string]json.RawMessage
			if err := json.Unmarshal(w.Body.Bytes(), &reply); err != nil {
				t.Fatal(err)
			}
			var got struct {
				Valid         bool   `json:"valid"`
				RejectionCode string `json:"rejection_code"`
				MaxTTLSeconds int64  `json:"max_ttl_seconds"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if got.Valid || !nebartvaRejectionCodes[got.RejectionCode] || got.RejectionCode != tc.code || got.MaxTTLSeconds != tc.maxTTL {
				t.Fatalf("reply %s, want code %s max_ttl_seconds %d", w.Body.String(), tc.code, tc.maxTTL)
			}
			if got.RejectionCode == "ttl_out_of_range" {
				if got.MaxTTLSeconds < 1 || got.MaxTTLSeconds > nebartvaMaxFiniteTTLSeconds {
					t.Fatalf("max_ttl_seconds %d outside Nebartva's accepted range", got.MaxTTLSeconds)
				}
			} else if _, present := reply["max_ttl_seconds"]; present {
				t.Fatalf("max_ttl_seconds sent with %s", got.RejectionCode)
			}
			for key := range reply {
				if key != "valid" && key != "rejection_code" && key != "max_ttl_seconds" {
					t.Fatalf("unexpected rejection field %q", key)
				}
			}
		})
	}
}

func TestGrantCallbackAuthenticatesBeforeReadingBody(t *testing.T) {
	token := strings.Repeat("s", 32)
	h := GrantCallback(token, "home", nil, nil)
	for _, auth := range []string{"", "Bearer other", "Bearer " + token + "x", token} {
		r := httptest.NewRequest(http.MethodPost, "/.well-known/nebartva/validate", strings.NewReader("{not json"))
		if auth != "" {
			r.Header.Set("Authorization", auth)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != 401 || w.Body.Len() != 0 {
			t.Fatal(auth, w.Code, w.Body.String())
		}
	}
}

func TestGrantCallbackValidReplyUnchanged(t *testing.T) {
	token := strings.Repeat("s", 32)
	valid := `{"agent_id":"relay.laptop","session_fingerprint":"session","type":"googs.photos.read","payload":{"resource":"googs","profile":"home","account_id":"google:123"},"requested":{"scope":"session","standing":false,"ttl_seconds":259200}}`
	h := GrantCallback(token, "home", map[string]core.Account{"personal": {Subject: "123"}}, map[string]bool{"googs.photos.read": true})
	r := httptest.NewRequest(http.MethodPost, "/.well-known/nebartva/validate", strings.NewReader(valid))
	r.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	want := `{"canonical_payload":{"resource":"googs","profile":"home","account_id":"google:123"},"canonical_type":"googs.photos.read","display":{"summary":"Allow the requesting session to use the selected account-bound capability.","title":"Google product access"},"requested_option":{"scope":"session","standing":false,"ttl_seconds":259200},"valid":true}` + "\n"
	if w.Code != 200 || w.Body.String() != want {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
}

func TestGrantCallbackCannotUseEmptySecret(t *testing.T) {
	h := GrantCallback("", "home", nil, nil)
	r := httptest.NewRequest(http.MethodPost, "/.well-known/nebartva/validate", strings.NewReader("{}"))
	r.Header.Set("Authorization", "Bearer ")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 401 {
		t.Fatal("empty configured token accepted")
	}
}
