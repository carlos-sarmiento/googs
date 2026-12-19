package accounts

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/secrets"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func TestUnknownExpiryForcesRefresh(t *testing.T) {
	token := initialToken(secrets.Token{AccessToken: "old", RefreshToken: "refresh"})
	if token.Valid() || token.RefreshToken != "refresh" {
		t.Fatal("unknown expiry accepted or refresh token lost")
	}

	token = initialToken(secrets.Token{AccessToken: "current", AccessTokenExpiresAt: time.Now().Add(time.Hour)})
	if !token.Valid() {
		t.Fatal("fresh token rejected")
	}
}

func TestGuardDeniesBeforeSending(t *testing.T) {
	for _, tc := range []struct {
		method, url string
		allow       bool
	}{
		{"GET", "https://www.googleapis.com/drive/v3/files", true},
		{"DELETE", "https://www.googleapis.com/drive/v3/files/a", false},
		{"GET", "https://googleapis.com.attacker.example/drive/v3/files", false},
		{"GET", "https://accounts.google.com/login", false},
		{"GET", "https://docs.google.com/document/d/doc_123/export?format=pdf&tab=t.1", true},
		{"POST", "https://docs.google.com/document/d/doc_123/export?format=pdf", false},
		{"GET", "https://docs.google.com/document/d/doc_123/edit", false},
		{"GET", "https://docs.google.com/accounts/login", false},
		{"GET", "https://docs.google.com.attacker.example/document/d/doc/export", false},
		{"GET", "https://docs.google.com:444/document/d/doc/export", false},
		{"GET", "http://www.googleapis.com/drive/v3/files", false},
	} {
		called := false
		tr := guardedTransport{next: roundTripFunc(func(*http.Request) (*http.Response, error) {
			called = true
			return &http.Response{StatusCode: 200}, nil
		})}
		ctx := core.WithAccess(context.Background(), core.Access{Capability: "googs.drive.read"})

		req, err := http.NewRequestWithContext(ctx, tc.method, tc.url, nil)
		if err != nil {
			t.Fatal(err)
		}

		resp, err := tr.RoundTrip(req)
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}

		if called != tc.allow || (err == nil) != tc.allow {
			t.Fatalf("%s %s: sent=%v err=%v", tc.method, tc.url, called, err)
		}
	}
}

func TestScopeAndIdentityIsolation(t *testing.T) {
	a := core.Account{Alias: "personal", Subject: "123", Client: "default", Selector: "one@example.test"}

	m := Manager{entries: map[string]entry{"personal": {account: a, scopes: map[string]bool{"https://www.googleapis.com/auth/drive": true}}}}
	if _, err := m.Client(a, "https://www.googleapis.com/auth/drive.readonly"); err != nil {
		t.Fatal(err)
	}

	if _, err := m.Client(a, "https://www.googleapis.com/auth/gmail.modify"); err == nil {
		t.Fatal("ungranted scope accepted")
	}

	a.Selector = "two@example.test"
	if _, err := m.Client(a); err == nil {
		t.Fatal("account selector substitution accepted")
	}
	accountsCopy := m.Accounts()
	delete(accountsCopy, "personal")

	if len(m.Accounts()) != 1 {
		t.Fatal("account map externally mutable")
	}
}
