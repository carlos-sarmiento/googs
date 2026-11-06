// Package nebartva implements the native, fail-closed resource boundary.
package nebartva

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/strictjson"
)

const AuthenticateVersion = "nebartva.request-authentication.v1"
const AuthorizeVersion = "nebartva.request-authorization.v1"

var agentID = regexp.MustCompile(`^(?:[a-z0-9][a-z0-9_-]{0,63}|[a-z0-9][a-z0-9_-]{0,62}\.[a-z0-9-]{1,64})$`)
var runtimeID = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

type Observed struct {
	Method         string            `json:"method"`
	PathQuery      string            `json:"path_query"`
	Headers        map[string]string `json:"headers"`
	BodySHA256     string            `json:"body_sha256"`
	IdempotencyKey string            `json:"idempotency_key,omitempty"`
}
type Capability struct {
	Type               string            `json:"type"`
	Payload            map[string]string `json:"payload"`
	Scope              string            `json:"scope"`
	AllowAgentFallback bool              `json:"allow_agent_fallback"`
}

func ProductCapability(profile string, account core.Account, product, effect string) Capability {
	return Capability{Type: "googs." + product + "." + effect, Payload: map[string]string{"resource": "googs", "profile": profile, "account_id": "google:" + account.Subject}, Scope: "session", AllowAgentFallback: true}
}

type Decision struct {
	Principal core.Principal
	ExpiresAt time.Time
}
type Authority interface {
	Check(context.Context, *http.Request, Observed, *Capability) (Decision, error)
}
type Client struct {
	URL, Token string
	HTTP       *http.Client
	Now        func() time.Time
}

func New(authorityURL, token string, timeout time.Duration) (*Client, error) {
	u, e := url.Parse(authorityURL)
	if e != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "127.0.0.1" || u.Hostname() == "localhost" || u.Hostname() == "::1"))) || token == "" || timeout <= 0 {
		return nil, core.E("invalid_argument", 400, "invalid authority configuration")
	}
	return &Client{URL: strings.TrimRight(authorityURL, "/"), Token: token, HTTP: &http.Client{Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, Now: time.Now}, nil
}
func unique(h http.Header, name string) (string, error) {
	v := h.Values(name)
	if len(v) == 0 {
		return "", nil
	}
	if len(v) != 1 || v[0] == "" || strings.TrimSpace(v[0]) != v[0] {
		return "", core.E("invalid_argument", 400, "duplicate or invalid semantic header")
	}
	return v[0], nil
}
func Observe(r *http.Request, digest [32]byte) (Observed, error) {
	if !strings.HasPrefix(r.RequestURI, "/") || strings.HasPrefix(r.RequestURI, "//") {
		return Observed{}, core.E("invalid_argument", 400, "invalid request target")
	}
	h := map[string]string{}
	for _, n := range []string{"content-type", "idempotency-key"} {
		v, e := unique(r.Header, n)
		if e != nil {
			return Observed{}, e
		}
		if v != "" {
			h[n] = v
		}
	}
	return Observed{Method: r.Method, PathQuery: r.RequestURI, Headers: h, BodySHA256: base64.RawURLEncoding.EncodeToString(digest[:]), IdempotencyKey: h["idempotency-key"]}, nil
}
func ObserveBytes(r *http.Request, body []byte) (Observed, error) {
	return Observe(r, sha256.Sum256(body))
}
func (c *Client) Check(ctx context.Context, r *http.Request, observed Observed, capability *Capability) (Decision, error) {
	token, e := unique(r.Header, "Nebartva-Request")
	if e != nil {
		return Decision{}, e
	}
	if token == "" || len(token) > 32768 {
		return Decision{}, core.E("unauthenticated", 401, "Nebartva request attestation required")
	}
	version, path := AuthenticateVersion, "/v1/request-authenticate"
	payload := map[string]any{"version": version, "request_attestation": token, "observed_request": observed, "include_principal": true}
	if capability != nil {
		version, path = AuthorizeVersion, "/v1/request-authorize"
		payload["version"] = version
		payload["capability"] = capability
		op := map[string]string{}
		if observed.IdempotencyKey != "" {
			op["operation_id"] = observed.IdempotencyKey
		}
		payload["operation"] = op
	}
	data, e := json.Marshal(payload)
	if e != nil {
		return Decision{}, unavailable()
	}
	req, e := http.NewRequestWithContext(ctx, http.MethodPost, c.URL+path, bytes.NewReader(data))
	if e != nil {
		return Decision{}, unavailable()
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("Content-Type", "application/json")
	resp, e := c.HTTP.Do(req)
	if e != nil {
		return Decision{}, unavailable()
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return Decision{}, unavailable()
	}
	data, e = io.ReadAll(io.LimitReader(resp.Body, 65537))
	if e != nil || len(data) > 65536 {
		return Decision{}, unavailable()
	}
	// The authority owns optional decision fields. Parse their types explicitly,
	// while rejecting duplicate keys throughout the document.
	var raw map[string]json.RawMessage
	if strictjson.Decode(data, &raw) != nil {
		return Decision{}, unavailable()
	}
	var v string
	var retry, allow *bool
	if json.Unmarshal(raw["version"], &v) != nil || v != version || json.Unmarshal(raw["retry"], &retry) != nil || retry == nil || *retry {
		return Decision{}, unavailable()
	}
	field := "authenticated"
	if capability != nil {
		field = "allowed"
	}
	if json.Unmarshal(raw[field], &allow) != nil || allow == nil {
		return Decision{}, unavailable()
	}
	if !*allow {
		status, code := 401, "unauthenticated"
		if capability != nil {
			status, code = 403, "permission_denied"
		}
		return Decision{}, core.E(code, status, "Nebartva denied this request")
	}
	var reason string
	if value, ok := raw["reason"]; ok && string(value) != "null" {
		if json.Unmarshal(value, &reason) != nil || reason != "" {
			return Decision{}, unavailable()
		}
	}
	expiry, ok := raw["expires_at"]
	if !ok {
		return Decision{}, unavailable()
	}
	var expires time.Time
	if string(expiry) != "null" {
		var seconds int64
		if json.Unmarshal(expiry, &seconds) != nil {
			return Decision{}, unavailable()
		}
		expires = time.Unix(seconds, 0)
		if !expires.After(c.Now()) {
			return Decision{}, unavailable()
		}
	} else if capability == nil {
		return Decision{}, unavailable()
	}
	var p core.Principal
	if strictjson.Decode(raw["principal"], &p) != nil || p.ServiceID != "" || p.ServiceName != "" || !agentID.MatchString(p.AgentID) || !runtimeID.MatchString(p.RuntimeID) || p.SessionFingerprint == "" || len(p.SessionFingerprint) > 128 {
		return Decision{}, unavailable()
	}
	if capability == nil {
		var agent string
		if json.Unmarshal(raw["agent_id"], &agent) != nil || agent != p.AgentID {
			return Decision{}, unavailable()
		}
	} else {
		var grant string
		if json.Unmarshal(raw["grant_id"], &grant) != nil || grant == "" {
			return Decision{}, unavailable()
		}
	}
	return Decision{Principal: p, ExpiresAt: expires}, nil
}
func unavailable() *core.Error {
	return core.E("authority_unavailable", 503, "Nebartva authority unavailable or invalid response")
}
