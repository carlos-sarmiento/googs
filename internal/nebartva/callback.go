package nebartva

import (
	"crypto/subtle"
	"encoding/json"
	"io"
	"net/http"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/strictjson"
)

// Session grant TTL bounds. maxGrantTTLSeconds is well inside Nebartva's
// finite TTL ceiling, so it is always a valid max_ttl_seconds reply.
const (
	minGrantTTLSeconds = 300
	maxGrantTTLSeconds = 259200
)

type grantRequest struct {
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

// rejection decodes b into in and returns the Nebartva rejection code for a
// request this callback cannot approve, or "" when the request is valid. Only
// codes Nebartva accepts are returned: request_invalid, capability_invalid,
// scope_unsupported, standing_unsupported, and ttl_out_of_range (the only one
// with a non-zero max_ttl_seconds).
func rejection(b []byte, in *grantRequest, profile string, accounts map[string]core.Account, capabilities map[string]bool) (string, int) {
	if strictjson.Decode(b, in) != nil || !agentID.MatchString(in.AgentID) || in.Session == "" {
		return "request_invalid", 0
	}
	known := false
	for _, a := range accounts {
		if "google:"+a.Subject == in.Payload.AccountID {
			known = true
		}
	}
	if !capabilities[in.Type] || in.Payload.Resource != "googs" || in.Payload.Profile != profile || !known {
		return "capability_invalid", 0
	}
	// Standing is checked before scope because Nebartva only sends standing
	// requests with scope=agent; standing_unsupported tells the agent to retry
	// as a finite session grant.
	if in.Requested.Standing == nil {
		return "request_invalid", 0
	}
	if *in.Requested.Standing {
		return "standing_unsupported", 0
	}
	if in.Requested.Scope != "session" {
		return "scope_unsupported", 0
	}
	if in.Requested.TTL == nil || *in.Requested.TTL < minGrantTTLSeconds || *in.Requested.TTL > maxGrantTTLSeconds {
		return "ttl_out_of_range", maxGrantTTLSeconds
	}
	return "", 0
}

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
		var in grantRequest
		if code, maxTTL := rejection(b, &in, profile, accounts, capabilities); code != "" {
			reply := map[string]any{"valid": false, "rejection_code": code}
			if maxTTL > 0 {
				reply["max_ttl_seconds"] = maxTTL
			}
			json.NewEncoder(w).Encode(reply)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"valid": true, "canonical_type": in.Type, "canonical_payload": in.Payload, "requested_option": in.Requested, "display": map[string]string{"title": "Google product access", "summary": "Allow the requesting session to use the selected account-bound capability."}})
	})
}
