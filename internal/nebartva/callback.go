package nebartva

import (
	"crypto/subtle"
	"encoding/json"
	"io"
	"net/http"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/strictjson"
)

// GrantCallback validates exact account-bound finite session grant requests.
func GrantCallback(token, profile string, accounts map[string]core.Account, capabilities map[string]bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		if r.Method != "POST" {
			w.WriteHeader(405)
			return
		}
		value, e := unique(r.Header, "Authorization")
		if len(token) < 32 || e != nil || subtle.ConstantTimeCompare([]byte(value), []byte("Bearer "+token)) != 1 {
			w.WriteHeader(401)
			return
		}
		b, e := io.ReadAll(http.MaxBytesReader(w, r.Body, 65536))
		if e != nil {
			w.WriteHeader(413)
			return
		}
		var in struct {
			AgentID string `json:"agent_id"`
			Session string `json:"session_fingerprint"`
			Type    string `json:"type"`
			Payload struct {
				Resource  string `json:"resource"`
				Profile   string `json:"profile"`
				AccountID string `json:"account_id"`
			} `json:"payload"`
			Requested struct {
				Scope    string `json:"scope"`
				Standing *bool  `json:"standing"`
				TTL      *int   `json:"ttl_seconds"`
			} `json:"requested"`
		}
		valid := strictjson.Decode(b, &in) == nil && agentID.MatchString(in.AgentID) && in.Session != "" && capabilities[in.Type] && in.Payload.Resource == "googs" && in.Payload.Profile == profile && in.Requested.Scope == "session" && in.Requested.Standing != nil && !*in.Requested.Standing && in.Requested.TTL != nil && *in.Requested.TTL >= 300 && *in.Requested.TTL <= 259200
		known := false
		for _, a := range accounts {
			if "google:"+a.Subject == in.Payload.AccountID {
				known = true
			}
		}
		if !valid || !known {
			json.NewEncoder(w).Encode(map[string]any{"valid": false, "rejection_code": "invalid_grant_request"})
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"valid": true, "canonical_type": in.Type, "canonical_payload": in.Payload, "requested_option": in.Requested, "display": map[string]string{"title": "Google product access", "summary": "Allow the requesting session to use the selected account-bound capability."}})
	})
}
