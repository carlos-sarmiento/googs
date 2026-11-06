package nebartva

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRevocationCallback(t *testing.T) {
	token := strings.Repeat("s", 32)
	valid := `{"grant_id":"grant-1","revoked_at":"2026-11-05T12:00:00Z","reason":"released"}`
	h := RevocationCallback(token)
	for _, tc := range []struct {
		name, method, body, auth string
		code                     int
	}{
		{"valid", http.MethodPost, valid, "Bearer " + token, 204},
		{"unix seconds", http.MethodPost, `{"grant_id":"grant-1","revoked_at":1762344000,"reason":"released"}`, "Bearer " + token, 204},
		{"grant only", http.MethodPost, `{"grant_id":"grant-1"}`, "Bearer " + token, 204},
		{"null time", http.MethodPost, `{"grant_id":"grant-1","revoked_at":null}`, "Bearer " + token, 204},
		{"fractional seconds", http.MethodPost, `{"grant_id":"grant-1","revoked_at":1.5}`, "Bearer " + token, 400},
		{"empty grant", http.MethodPost, `{"grant_id":"","revoked_at":1762344000}`, "Bearer " + token, 400},
		{"wrong reason type", http.MethodPost, `{"grant_id":"grant-1","reason":7}`, "Bearer " + token, 400},
		{"extra field", http.MethodPost, strings.Replace(valid, `}`, `,"extra":1}`, 1), "Bearer " + token, 204},
		{"missing bearer", http.MethodPost, valid, "", 401},
		{"wrong bearer", http.MethodPost, valid, "Bearer " + strings.Repeat("t", 32), 401},
		{"basic scheme", http.MethodPost, valid, "Basic " + token, 401},
		{"get", http.MethodGet, "", "Bearer " + token, 405},
		{"malformed JSON", http.MethodPost, `{"grant_id":`, "Bearer " + token, 400},
		{"not an object", http.MethodPost, `[]`, "Bearer " + token, 400},
		{"trailing content", http.MethodPost, valid + `{}`, "Bearer " + token, 400},
		{"missing grant", http.MethodPost, `{"revoked_at":"2026-11-05T12:00:00Z","reason":"x"}`, "Bearer " + token, 400},
		{"bad time", http.MethodPost, strings.Replace(valid, "2026-11-05T12:00:00Z", "yesterday", 1), "Bearer " + token, 400},
		{"wrong type", http.MethodPost, strings.Replace(valid, `"grant-1"`, `1`, 1), "Bearer " + token, 400},
		{"oversized", http.MethodPost, `{"grant_id":"` + strings.Repeat("g", 16<<10) + `","revoked_at":"2026-11-05T12:00:00Z","reason":"x"}`, "Bearer " + token, 413},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(tc.method, "/.well-known/nebartva/revocations", strings.NewReader(tc.body))
			if tc.auth != "" {
				r.Header.Set("Authorization", tc.auth)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != tc.code {
				t.Fatal(w.Code, w.Body.String())
			}
		})
	}
	r := httptest.NewRequest(http.MethodPost, "/.well-known/nebartva/revocations", strings.NewReader(valid))
	r.Header.Add("Authorization", "Bearer "+token)
	r.Header.Add("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 401 {
		t.Fatal("duplicate credentials accepted")
	}
}

func TestRevocationCallbackCannotUseEmptySecret(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/.well-known/nebartva/revocations", strings.NewReader(`{"grant_id":"g","revoked_at":"2026-11-05T12:00:00Z","reason":""}`))
	r.Header.Set("Authorization", "Bearer ")
	w := httptest.NewRecorder()
	RevocationCallback("").ServeHTTP(w, r)
	if w.Code != 401 {
		t.Fatal("empty configured token accepted")
	}
}
