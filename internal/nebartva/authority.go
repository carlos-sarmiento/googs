// Package nebartva is Googs's fail-closed resource boundary on top of the
// shared resource package (github.com/carlos-sarmiento/nebartva/go/nebartvaresource).
// It keeps only Googs's own policy: account-bound product capabilities, the
// binding of buffered bodies, spooled uploads and file-transfer operations
// (each authorized with a SHA-256 Googs computed from the bytes it received,
// never one read from the attestation), the 32 KiB attestation cap, and the
// grant validation policy.
package nebartva

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/textproto"
	"strings"
	"time"

	"github.com/carlos-sarmiento/nebartva/go/nebartvaresource"

	"github.com/carlos-sarmiento/googs/internal/core"
)

// Wire versions of the authority answers, for synthetic authorities in tests
// and the container smoke test.
const (
	AuthenticateVersion = "nebartva.request-authentication.v1"
	AuthorizeVersion    = "nebartva.request-authorization.v1"
)

// MaxAttestationBytes caps the Nebartva-Request header Googs accepts. The HTTP
// server admits a 64 KiB request head, enough for a relayed attestation of
// this size alongside ordinary headers.
const MaxAttestationBytes = 32 << 10

// Observed is the request binding the authority compares with the signed
// request: the method, raw request target, selected headers, and the
// unpadded base64url SHA-256 of the body bytes Googs received.
type Observed struct {
	Method         string            `json:"method"`
	PathQuery      string            `json:"path_query"`
	Headers        map[string]string `json:"headers"`
	BodySHA256     string            `json:"body_sha256"`
	IdempotencyKey string            `json:"idempotency_key,omitempty"`
}

// Capability is an account-bound product capability. The authority is always
// asked by session; agent grants also cover a session ask.
type Capability struct {
	Type    string            `json:"type"`
	Payload map[string]string `json:"payload"`
}

func ProductCapability(profile string, account core.Account, product, effect string) Capability {
	return Capability{Type: "googs." + product + "." + effect, Payload: map[string]string{"resource": "googs", "profile": profile, "account_id": "google:" + account.Subject}}
}

type Decision struct {
	Principal core.Principal
	// ExpiresAt is the grant's or identity's expiry; zero for a standing grant.
	ExpiresAt time.Time
}

// Authority verifies one observed request: with a capability it authorizes,
// without one it authenticates the caller (discovery, listings, and lookups
// that must not reveal whether a transfer exists).
type Authority interface {
	Check(context.Context, *http.Request, Observed, *Capability) (Decision, error)
}

// Client is the Authority backed by the shared resource package.
type Client struct {
	resource *nebartvaresource.Authorizer
}

// New builds the authority client for a loaded nebartva block.
func New(config *nebartvaresource.Config, options ...nebartvaresource.AuthorizerOption) *Client {
	return &Client{resource: nebartvaresource.NewAuthorizer(config, options...)}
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

// Observe builds the binding of r for a body whose SHA-256 Googs computed
// from the bytes it received (a buffered body or a fully spooled upload).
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

// Check verifies observed with a fresh online decision. The attestation is
// r's Nebartva-Request header, passed through unchanged; the identity comes
// only from the principal the authority verified.
func (c *Client) Check(ctx context.Context, r *http.Request, observed Observed, capability *Capability) (Decision, error) {
	attestations := r.Header.Values(nebartvaresource.AttestationHeader)
	if len(attestations) == 1 && len(attestations[0]) > MaxAttestationBytes {
		return Decision{}, core.E("unauthenticated", 401, "Nebartva request attestation exceeds 32 KiB")
	}
	if observed.BodySHA256 == "" {
		return Decision{}, core.E("invalid_argument", 400, "request body digest required")
	}
	header := http.Header{}
	for _, value := range attestations {
		header.Add(nebartvaresource.AttestationHeader, value)
	}
	for name, value := range observed.Headers {
		header.Set(textproto.CanonicalMIMEHeaderKey(name), value)
	}
	if observed.IdempotencyKey != "" && header.Get("Idempotency-Key") == "" {
		header.Set("Idempotency-Key", observed.IdempotencyKey)
	}
	facts := nebartvaresource.RequestFacts{Method: observed.Method, Target: observed.PathQuery, Path: r.URL.Path, Header: header, BodySHA256: observed.BodySHA256}
	if capability == nil {
		authentication, err := c.resource.Authenticate(ctx, facts)
		if err != nil {
			return Decision{}, publicError(err)
		}
		return Decision{Principal: principal(authentication.Principal), ExpiresAt: authentication.ExpiresAt}, nil
	}
	authorization, err := c.resource.Authorize(ctx, facts, nebartvaresource.WithCapability(nebartvaresource.Capability{Type: capability.Type, Payload: capability.Payload}))
	if err != nil {
		return Decision{}, publicError(err)
	}
	decision := Decision{Principal: principal(authorization.Principal)}
	if authorization.ExpiresAt != nil {
		decision.ExpiresAt = *authorization.ExpiresAt
	}
	return decision, nil
}

func principal(p nebartvaresource.Principal) core.Principal {
	return core.Principal{AgentID: p.AgentID, RuntimeID: p.RuntimeID, SessionFingerprint: p.SessionFingerprint, RelayID: p.RelayID}
}

// publicError maps a package failure to Googs's error vocabulary. Messages
// never include attestations, tokens, or authority answers.
func publicError(err error) *core.Error {
	resourceErr, ok := nebartvaresource.AsError(err)
	if !ok {
		return core.E("internal", 500, "Nebartva request could not be checked")
	}
	switch resourceErr.Category {
	case nebartvaresource.CategoryAttestationRequired:
		return core.E("unauthenticated", 401, "Nebartva request attestation required")
	case nebartvaresource.CategoryHeadersInvalid:
		return core.E("unauthenticated", 401, "invalid Nebartva request headers")
	case nebartvaresource.CategoryIdentityInvalid:
		return core.E("unauthenticated", 401, "Nebartva denied this request")
	case nebartvaresource.CategoryReplayDetected:
		return core.E("unauthenticated", 401, "Nebartva request attestation already used; sign a fresh request")
	case nebartvaresource.CategoryGrantRequired:
		message := "Nebartva denied this request"
		if resourceErr.Reason != "" {
			message += " (" + resourceErr.Reason + ")"
		}
		return core.E("permission_denied", 403, message)
	case nebartvaresource.CategoryRequestInvalid:
		return core.E("invalid_argument", 400, "invalid request binding")
	}
	return core.E("authority_unavailable", 503, "Nebartva authority unavailable or invalid response")
}
