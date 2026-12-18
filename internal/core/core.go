// Package core defines request-scoped identities and safe public errors.
package core

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	ft "github.com/carlos-sarmiento/nebartva/pkg/filetransfers"
	"google.golang.org/api/googleapi"
)

type Principal struct {
	ServiceID          string `json:"service_id,omitempty"`
	ServiceName        string `json:"service_name,omitempty"`
	AgentID            string `json:"agent_id"`
	RuntimeID          string `json:"runtime_id"`
	SessionFingerprint string `json:"session_fingerprint"`
	RelayID            string `json:"relay_id,omitempty"`
}

type Account struct {
	Alias    string `json:"alias" yaml:"alias"`
	Selector string `json:"-" yaml:"selector"`
	Subject  string `json:"subject" yaml:"subject"`
	Client   string `json:"-" yaml:"client"`
}

type Access struct {
	// Domain request binding is set only by the verified MCP dispatcher.
	TransferOperation string
	TransferArguments json.RawMessage
	TransferEmbedded  map[string]json.RawMessage
	TransferContext   context.Context
	Principal         Principal
	Account           Account
	Profile           string
	Capability        string
	ExpiresAt         time.Time
}

type accessKey struct{}

func WithAccess(ctx context.Context, access Access) context.Context {
	return context.WithValue(ctx, accessKey{}, access)
}

func AccessFrom(ctx context.Context) (Access, bool) {
	a, ok := ctx.Value(accessKey{}).(Access)
	return a, ok
}

type Error struct {
	PartialResult json.RawMessage `json:"partial_result,omitempty"`
	Code          string          `json:"code"`
	Message       string          `json:"message"`
	Retryable     bool            `json:"retryable"`
	Status        int             `json:"-"`
}

func (e *Error) Error() string { return e.Message }
func E(code string, status int, message string) *Error {
	return &Error{Code: code, Status: status, Message: message}
}

func PublicError(err error) *Error {
	var transfer *ft.StoreError
	if errors.As(err, &transfer) {
		status := map[string]int{"invalid_argument": 400, "unauthenticated": 401, "permission_denied": 403, "not_found": 404, "conflict": 409, "transfer_not_ready": 409, "transfer_in_use": 409, "transfer_expired": 410, "too_large": 413, "quota_exceeded": 429, "unavailable": 503}[transfer.Code]
		if status == 0 {
			status = 503
		}
		return &Error{Code: transfer.Code, Message: transfer.Message, Retryable: transfer.Retryable, Status: status}
	}
	if errors.Is(err, ft.ErrInvalid) {
		return E("invalid_argument", 400, "invalid transfer metadata")
	}
	var e *Error
	if errors.As(err, &e) {
		return e
	}
	if errors.Is(err, context.Canceled) {
		return E("cancelled", 499, "request cancelled")
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return E("deadline_exceeded", 504, "request deadline exceeded")
	}
	// Classify only structured provider status, never provider text: response
	// bodies can contain account identifiers, request URLs, or credentials.
	var googleError *googleapi.Error
	var statusError interface{ HTTPStatusCode() int }
	if (errors.As(err, &googleError) && googleError.Code == 404) ||
		(errors.As(err, &statusError) && statusError.HTTPStatusCode() == 404) {
		return E("not_found", 404, "requested resource not found")
	}
	return E("provider_error", 502, "provider operation failed")
}

// BeforeEffect marks a failure proven to occur before any provider mutation.
// Never wrap transport failures or an error after an earlier batch item wrote.
func BeforeEffect(err error) error {
	if err == nil {
		return nil
	}
	return &BeforeEffectError{Err: err}
}

type BeforeEffectError struct{ Err error }

func (e *BeforeEffectError) Error() string { return e.Err.Error() }
func (e *BeforeEffectError) Unwrap() error { return e.Err }

// OwnerID and OwnerScope isolate service tokens from agent/session ownership.
// The shared transfer engine calls its opaque owner keys AgentID and Session;
// services use namespaced token keys there, never Nebartva identities or sessions.
func (p Principal) OwnerID() string {
	if p.ServiceID != "" {
		return "service:" + p.ServiceID
	}
	return p.AgentID
}

func (p Principal) OwnerScope() string {
	if p.ServiceID != "" {
		return "token:" + p.ServiceID
	}
	return p.SessionFingerprint
}
