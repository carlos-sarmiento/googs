// Package accounts resolves immutable principals and shares OAuth refresh state.
package accounts

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"

	"github.com/carlos-sarmiento/googs/internal/config"
	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/googleapi"
	"github.com/carlos-sarmiento/googs/internal/secrets"
)

var (
	aliasPattern   = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,63}$`)
	subjectPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,255}$`)
)

type Provider interface {
	Client(core.Account, ...string) (*http.Client, error)
}

var (
	errNoAccounts                   = errors.New("at least one Google account is required")
	errInvalidAccountConfig         = errors.New("invalid account configuration")
	errAccountNotAuthenticated      = errors.New("configured Google account is not authenticated")
	errSubjectMismatch              = errors.New("configured Google subject does not match stored OAuth identity")
	errClientCredentialsUnavailable = errors.New("Google OAuth client credentials unavailable") //nolint:staticcheck // ST1005: existing message text is preserved byte-for-byte; "Google" is a proper noun.
	errTooManyRedirects             = errors.New("too many redirects")
	errRedirectNotPermitted         = errors.New("provider redirect not permitted")
)

type entry struct {
	account core.Account
	scopes  map[string]bool
	source  oauth2.TokenSource
}
type Manager struct{ entries map[string]entry }

type CredentialsReader interface {
	Read(string) (config.ClientCredentials, error)
}

func New(ctx context.Context, accounts map[string]core.Account, store secrets.Store, credentials CredentialsReader) (*Manager, error) {
	if len(accounts) == 0 {
		return nil, errNoAccounts
	}
	m := &Manager{entries: map[string]entry{}}
	sources := map[string]oauth2.TokenSource{}

	for alias, a := range accounts {
		if !aliasPattern.MatchString(alias) || !subjectPattern.MatchString(a.Subject) || a.Selector == "" {
			return nil, errInvalidAccountConfig
		}
		a.Alias = alias

		token, err := store.GetToken(a.Client, a.Selector)
		if err != nil {
			return nil, errAccountNotAuthenticated
		}

		if token.Subject != a.Subject {
			return nil, errSubjectMismatch
		}

		cred, err := credentials.Read(a.Client)
		if err != nil {
			return nil, errClientCredentialsUnavailable
		}
		key := a.Client + "\x00" + a.Subject

		ts := sources[key]
		if ts == nil {
			cfg := oauth2.Config{ClientID: cred.ClientID, ClientSecret: cred.ClientSecret, Endpoint: google.Endpoint}
			refreshCtx := context.WithValue(ctx, oauth2.HTTPClient, &http.Client{Timeout: 30 * time.Second})
			initial := initialToken(token)
			ts = &persistingSource{source: cfg.TokenSource(refreshCtx, initial), store: store, account: a, token: token}
			sources[key] = ts
		}

		scopes := map[string]bool{}
		for _, scope := range token.Scopes {
			scopes[scope] = true
		}
		m.entries[alias] = entry{a, scopes, ts}
	}

	return m, nil
}

func (m *Manager) Accounts() map[string]core.Account {
	out := map[string]core.Account{}
	for k, v := range m.entries {
		out[k] = v.account
	}

	return out
}

func (m *Manager) Client(a core.Account, required ...string) (*http.Client, error) {
	e, ok := m.entries[a.Alias]
	if !ok || e.account.Subject != a.Subject || e.account.Client != a.Client || e.account.Selector != a.Selector {
		return nil, core.E("account_unavailable", 503, "Google account is unavailable")
	}

	for _, scope := range required {
		if !hasScope(e.scopes, scope) {
			return nil, core.E("oauth_scope_required", 403, "Google account requires additional OAuth authorization")
		}
	}

	return &http.Client{Transport: guardedTransport{next: &oauth2.Transport{Source: e.source, Base: http.DefaultTransport}}, Timeout: 30 * time.Minute, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return errTooManyRedirects
		}

		if !providerDestination(req) {
			return errRedirectNotPermitted
		}

		return nil
	}}, nil
}

func googleMediaHost(host string) bool {
	host = strings.ToLower(host)
	return host == "googleapis.com" || strings.HasSuffix(host, ".googleapis.com") || host == "googleusercontent.com" || strings.HasSuffix(host, ".googleusercontent.com")
}

type persistingSource struct {
	mu      sync.Mutex
	source  oauth2.TokenSource
	store   secrets.Store
	account core.Account
	token   secrets.Token
}

func (s *persistingSource) Token() (*oauth2.Token, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	t, e := s.source.Token()
	if e != nil {
		return nil, core.E("account_unavailable", 503, "Google OAuth refresh failed; operator reauthorization required")
	}

	if t.AccessToken != s.token.AccessToken || t.RefreshToken != "" && t.RefreshToken != s.token.RefreshToken || !t.Expiry.Equal(s.token.AccessTokenExpiresAt) {
		next := s.token
		next.AccessToken = t.AccessToken

		next.AccessTokenExpiresAt = t.Expiry
		if t.RefreshToken != "" {
			next.RefreshToken = t.RefreshToken
		}

		if e = s.store.SetToken(s.account.Client, s.account.Selector, next); e != nil {
			return nil, core.E("account_unavailable", 503, "unable to persist refreshed OAuth credentials")
		}
		s.token = next
	}

	return t, nil
}

func hasScope(scopes map[string]bool, scope string) bool {
	if scopes[scope] {
		return true
	}

	stronger := map[string][]string{
		"https://www.googleapis.com/auth/drive.activity.readonly":        {"https://www.googleapis.com/auth/drive.activity"},
		"https://www.googleapis.com/auth/cloud-identity.groups.readonly": {"https://www.googleapis.com/auth/cloud-identity.groups"},
		"https://www.googleapis.com/auth/drive.labels.readonly":          {"https://www.googleapis.com/auth/drive.labels"},
		"https://www.googleapis.com/auth/drive.admin.labels.readonly":    {"https://www.googleapis.com/auth/drive.admin.labels"},
		"https://www.googleapis.com/auth/gmail.insert":                   {"https://www.googleapis.com/auth/gmail.modify", "https://mail.google.com/"},
		"https://www.googleapis.com/auth/gmail.labels":                   {"https://www.googleapis.com/auth/gmail.modify", "https://mail.google.com/"},
		"https://www.googleapis.com/auth/youtube.readonly":               {"https://www.googleapis.com/auth/youtube", "https://www.googleapis.com/auth/youtube.force-ssl"},
		"https://www.googleapis.com/auth/gmail.compose":                  {"https://www.googleapis.com/auth/gmail.modify", "https://mail.google.com/"},
		"https://www.googleapis.com/auth/gmail.send":                     {"https://www.googleapis.com/auth/gmail.compose", "https://www.googleapis.com/auth/gmail.modify", "https://mail.google.com/"},
		"https://www.googleapis.com/auth/gmail.modify":                   {"https://mail.google.com/"},
		"https://www.googleapis.com/auth/drive.readonly":                 {"https://www.googleapis.com/auth/drive"},
		"https://www.googleapis.com/auth/gmail.readonly":                 {"https://www.googleapis.com/auth/gmail.modify", "https://mail.google.com/"},
		"https://www.googleapis.com/auth/calendar.readonly":              {"https://www.googleapis.com/auth/calendar"},
		"https://www.googleapis.com/auth/documents.readonly":             {"https://www.googleapis.com/auth/documents"},
		"https://www.googleapis.com/auth/spreadsheets.readonly":          {"https://www.googleapis.com/auth/spreadsheets"},
		"https://www.googleapis.com/auth/presentations.readonly":         {"https://www.googleapis.com/auth/presentations"},
		"https://www.googleapis.com/auth/contacts.readonly":              {"https://www.googleapis.com/auth/contacts"},
	}
	for _, candidate := range stronger[scope] {
		if scopes[candidate] {
			return true
		}
	}

	return false
}

type guardedTransport struct{ next http.RoundTripper }

func (g guardedTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if !providerDestination(r) {
		return nil, core.E("permission_denied", 403, "Google client destination is not allowed")
	}

	if a, ok := core.AccessFrom(r.Context()); ok && strings.HasSuffix(a.Capability, ".read") && !googleapi.ReadOnlyRequestAllowed(r) {
		return nil, core.E("permission_denied", 403, "read operation attempted a mutating request")
	}

	return g.next.RoundTrip(r) //nolint:wrapcheck // RoundTripper passthrough: net/http relies on the transport's original error values.
}

// An expiry-less cached token must be refreshed: oauth2 otherwise treats it as
// valid forever, including credentials migrated from older storage formats.
func initialToken(t secrets.Token) *oauth2.Token {
	token := &oauth2.Token{AccessToken: t.AccessToken, RefreshToken: t.RefreshToken, Expiry: t.AccessTokenExpiresAt, TokenType: "Bearer"}
	if token.Expiry.IsZero() {
		token.AccessToken = ""
	}

	return token
}

var docsExportPath = regexp.MustCompile(`^/document/d/[A-Za-z0-9_-]+/export$`)

func providerDestination(r *http.Request) bool {
	if r.URL == nil || r.URL.Scheme != "https" || r.URL.User != nil || (r.URL.Port() != "" && r.URL.Port() != "443") {
		return false
	}

	if googleMediaHost(r.URL.Hostname()) {
		return true
	}

	return r.URL.Hostname() == "docs.google.com" && (r.Method == http.MethodGet || r.Method == http.MethodHead) && docsExportPath.MatchString(r.URL.Path)
}
