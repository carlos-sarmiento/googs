package core_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"google.golang.org/api/googleapi"

	"github.com/carlos-sarmiento/googs/internal/core"
	provider "github.com/carlos-sarmiento/googs/internal/googleapi"
)

// Test sentinels keep the provider error text static for err113.
var (
	errProviderSecret = errors.New("private-account-and-provider-body")
	errNotFoundText   = errors.New("404 NOT_FOUND")
)

func TestPublicErrorProviderNotFound(t *testing.T) {
	const secret = "private-account-and-provider-body"
	for name, err := range map[string]error{
		"gmail":         &googleapi.Error{Code: http.StatusNotFound, Message: secret, Body: secret, Header: http.Header{"Authorization": {secret}}},
		"photos_picker": &provider.HTTPStatusError{Code: http.StatusNotFound, Status: "NOT_FOUND", Err: errProviderSecret},
	} {
		t.Run(name, func(t *testing.T) {
			got := core.PublicError(fmt.Errorf("request %s: %w", secret, err))
			if got.Code != "not_found" || got.Status != http.StatusNotFound || got.Retryable || got.Message != "requested resource not found" {
				t.Fatalf("unexpected public error: %+v", got)
			}

			encoded, err := json.Marshal(got)
			if err != nil {
				t.Fatal(err)
			}

			if strings.Contains(string(encoded), secret) {
				t.Fatalf("provider details leaked: %s", encoded)
			}
		})
	}
}

func TestPublicErrorPreservesOtherClassifications(t *testing.T) {
	for _, tc := range []struct {
		name   string
		err    error
		code   string
		status int
	}{
		{"provider_permission", &googleapi.Error{Code: 403, Message: "not found"}, "provider_error", 502},
		{"provider_server", &provider.HTTPStatusError{Code: 500, Err: errNotFoundText}, "provider_error", 502},
		{"text_only", errNotFoundText, "provider_error", 502},
		{"cancelled", fmt.Errorf("wrapped: %w", context.Canceled), "cancelled", 499},
		{"deadline", context.DeadlineExceeded, "deadline_exceeded", 504},
		{"partial", core.E("partial_effect", 409, "batch partially completed"), "partial_effect", 409},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := core.PublicError(tc.err)
			if got.Code != tc.code || got.Status != tc.status {
				t.Fatalf("unexpected public error: %+v", got)
			}
		})
	}
}
