// Package core defines request-scoped identities and safe public errors.
package core

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"google.golang.org/api/googleapi"
)

type Principal struct {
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
	Principal  Principal
	Account    Account
	Profile    string
	Capability string
	ExpiresAt  time.Time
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
