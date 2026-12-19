package nebartva

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/carlos-sarmiento/nebartva/go/nebartvaresource"

	"github.com/carlos-sarmiento/googs/internal/core"
)

const validationToken = "validation-token-0123456789abcdefghij"

const validGrant = `{"agent_id":"relay.laptop","session_fingerprint":"session","type":"googs.photos.read","payload":{"resource":"googs","profile":"home","account_id":"google:123"},"requested":{"scope":"session","standing":false,"ttl_seconds":300}}`

func callbackConfig(t *testing.T) *nebartvaresource.Config {
	t.Helper()

	config, err := nebartvaresource.LoadConfig(map[string]any{
		"authority_url": "https://nebartva.example.test", "service_id": "googs",
		"service_token": "service-token-0123456789abcdefghijkl", "validation_token": validationToken,
	})
	if err != nil {
		t.Fatal(err)
	}

	return config
}

func validationHandler(t *testing.T) http.Handler {
	t.Helper()

	return nebartvaresource.ValidationHandler(callbackConfig(t), ValidationPolicy("home", map[string]core.Account{"personal": {Subject: "123"}}, map[string]bool{"googs.photos.read": true}))
}

func validateBody(t *testing.T, h http.Handler, auth, body string) *httptest.ResponseRecorder {
	t.Helper()

	r := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/.well-known/nebartva/validate", strings.NewReader(body))
	if auth != "" {
		r.Header.Set("Authorization", auth)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)

	return w
}

func TestValidationPolicyAcceptsExactSessionAccountGrants(t *testing.T) {
	h := validationHandler(t)
	for _, tc := range []struct {
		name, body string
	}{
		{"minimum TTL", validGrant},
		{"maximum TTL", strings.Replace(validGrant, `"ttl_seconds":300`, `"ttl_seconds":259200`, 1)},
		{"longest issuer agent ID", strings.Replace(validGrant, "relay.laptop", strings.Repeat("a", 63)+"."+strings.Repeat("b", 64), 1)},
		{"ordinary agent ID", strings.Replace(validGrant, "relay.laptop", "agent-1", 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := validateBody(t, h, "Bearer "+validationToken, tc.body)

			var reply map[string]any
			if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &reply) != nil || reply["valid"] != true {
				t.Fatalf("%d %s", w.Code, w.Body.String())
			}

			if reply["canonical_type"] != "googs.photos.read" || reply["canonical_payload"].(map[string]any)["account_id"] != "google:123" || reply["display"].(map[string]any)["title"] != "Google product access" {
				t.Fatalf("answer %s", w.Body.String())
			}
			var request struct {
				Requested json.RawMessage `json:"requested"`
			}
			json.Unmarshal([]byte(tc.body), &request)

			echoed, _ := json.Marshal(reply["requested_option"])
			if string(echoed) != string(request.Requested) {
				t.Fatalf("requested option %s, want %s", echoed, request.Requested)
			}
		})
	}
}

func TestValidationPolicyRejectionCodes(t *testing.T) {
	h := validationHandler(t)
	for _, tc := range []struct {
		name, body, code string
		maxTTL           int64
	}{
		{"malformed JSON", `{`, "request_invalid", 0},
		{"empty body", ``, "request_invalid", 0},
		{"trailing content", validGrant + `{}`, "request_invalid", 0},
		{"unknown field", strings.Replace(validGrant, `"type"`, `"extra":1,"type"`, 1), "request_invalid", 0},
		{"duplicate field", strings.Replace(validGrant, `"standing":false`, `"standing":true,"standing":false`, 1), "request_invalid", 0},
		{"wrong field type", strings.Replace(validGrant, `"ttl_seconds":300`, `"ttl_seconds":"300"`, 1), "request_invalid", 0},
		{"fractional TTL", strings.Replace(validGrant, `"ttl_seconds":300`, `"ttl_seconds":300.5`, 1), "request_invalid", 0},
		{"invalid agent ID", strings.Replace(validGrant, "relay.laptop", "Bad Agent", 1), "request_invalid", 0},
		{"overlong issuer agent ID", strings.Replace(validGrant, "relay.laptop", strings.Repeat("a", 64)+"."+strings.Repeat("b", 64), 1), "request_invalid", 0},
		{"missing session", strings.Replace(validGrant, `"session_fingerprint":"session"`, `"session_fingerprint":""`, 1), "request_invalid", 0},
		{"missing standing", strings.Replace(validGrant, `"standing":false,`, ``, 1), "request_invalid", 0},
		{"missing payload", strings.Replace(validGrant, `"payload":{"resource":"googs","profile":"home","account_id":"google:123"},`, ``, 1), "request_invalid", 0},
		{"missing scope", strings.Replace(validGrant, `"scope":"session",`, ``, 1), "request_invalid", 0},
		{"missing TTL", strings.Replace(validGrant, `,"ttl_seconds":300`, ``, 1), "request_invalid", 0},
		{"zero TTL", strings.Replace(validGrant, `"ttl_seconds":300`, `"ttl_seconds":0`, 1), "request_invalid", 0},
		{"standing session", strings.Replace(validGrant, `"standing":false`, `"standing":true`, 1), "request_invalid", 0},
		{"unknown capability", strings.Replace(validGrant, "googs.photos.read", "googs.gmail.read", 1), "capability_invalid", 0},
		{"legacy capability", strings.Replace(validGrant, "googs.photos.read", "gog.photos.read", 1), "capability_invalid", 0},
		{"wrong resource", strings.Replace(validGrant, `"resource":"googs"`, `"resource":"gog"`, 1), "capability_invalid", 0},
		{"wrong profile", strings.Replace(validGrant, `"profile":"home"`, `"profile":"work"`, 1), "capability_invalid", 0},
		{"unknown account", strings.Replace(validGrant, "google:123", "google:456", 1), "capability_invalid", 0},
		{"extra payload member", strings.Replace(validGrant, `"account_id":"google:123"`, `"account_id":"google:123","all":"yes"`, 1), "capability_invalid", 0},
		{"agent scope", strings.Replace(validGrant, `"scope":"session"`, `"scope":"agent"`, 1), "scope_unsupported", 0},
		{"standing agent", strings.Replace(strings.Replace(validGrant, `"scope":"session"`, `"scope":"agent"`, 1), `"standing":false,"ttl_seconds":300`, `"standing":true`, 1), "standing_unsupported", 0},
		{"short TTL", strings.Replace(validGrant, `"ttl_seconds":300`, `"ttl_seconds":299`, 1), "ttl_out_of_range", 259200},
		{"long TTL", strings.Replace(validGrant, `"ttl_seconds":300`, `"ttl_seconds":259201`, 1), "ttl_out_of_range", 259200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := validateBody(t, h, "Bearer "+validationToken, tc.body)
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
			json.Unmarshal(w.Body.Bytes(), &got)

			if got.Valid || got.RejectionCode != tc.code || got.MaxTTLSeconds != tc.maxTTL {
				t.Fatalf("reply %s, want code %s max_ttl_seconds %d", w.Body.String(), tc.code, tc.maxTTL)
			}

			for key := range reply {
				if key != "valid" && key != "rejection_code" && key != "max_ttl_seconds" {
					t.Fatalf("unexpected rejection field %q", key)
				}
			}
		})
	}
}

func TestCallbacksAuthenticateBeforeReadingBody(t *testing.T) {
	config := callbackConfig(t)
	for name, h := range map[string]http.Handler{"validation": validationHandler(t), "revocation": nebartvaresource.RevocationHandler(config, nil)} {
		for _, auth := range []string{"", "Bearer other", "Bearer " + validationToken + "x", validationToken, "Bearer service-token-0123456789abcdefghijkl"} {
			w := validateBody(t, h, auth, "{not json")
			if w.Code != 401 {
				t.Fatal(name, auth, w.Code, w.Body.String())
			}
		}
		r := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/", strings.NewReader(validGrant))
		r.Header.Add("Authorization", "Bearer "+validationToken)
		r.Header.Add("Authorization", "Bearer "+validationToken)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)

		if w.Code != 401 {
			t.Fatal(name, "duplicate credentials accepted")
		}
	}
}

func TestRevocationAcknowledgedWithoutGrantState(t *testing.T) {
	h := nebartvaresource.RevocationHandler(callbackConfig(t), nil)
	for _, tc := range []struct {
		name, method, body string
		code               int
	}{
		{"RFC 3339", http.MethodPost, `{"grant_id":"grant-1","revoked_at":"2026-11-05T12:00:00Z","reason":"released"}`, 204},
		{"unix seconds", http.MethodPost, `{"grant_id":"grant-1","revoked_at":1762344000}`, 204},
		{"unknown field", http.MethodPost, `{"grant_id":"grant-1","extra":true}`, 204},
		{"missing grant", http.MethodPost, `{"revoked_at":1}`, 400},
		{"bad time", http.MethodPost, `{"grant_id":"g","revoked_at":"yesterday"}`, 400},
		{"malformed", http.MethodPost, `{`, 400},
		{"get", http.MethodGet, ``, 405},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequestWithContext(context.Background(), tc.method, "/.well-known/nebartva/revocations", strings.NewReader(tc.body))
			r.Header.Set("Authorization", "Bearer "+validationToken)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)

			if w.Code != tc.code {
				t.Fatal(w.Code, w.Body.String())
			}
		})
	}
}
