package calendar

import (
	"errors"
	"strings"
	"sync"

	"github.com/carlos-sarmiento/googs/internal/zoom"
)

// Zoom bindings are operator-owned and keyed by the immutable Google account
// alias. Credentials never come from MCP arguments or ambient environment.
type ZoomConfig struct {
	AccountID    string `yaml:"account_id"`
	ClientID     string `yaml:"client_id"`
	ClientSecret string `yaml:"client_secret"`
}

var (
	errZoomBindingIncomplete = errors.New("Zoom binding requires account_id, client_id and client_secret") //nolint:staticcheck // ST1005: existing user-visible text, "Zoom" is a product name
	errZoomBindingInvalid    = errors.New("invalid Zoom account binding")
)

func (c ZoomConfig) Validate() error {
	if strings.TrimSpace(c.AccountID) == "" || strings.TrimSpace(c.ClientID) == "" || strings.TrimSpace(c.ClientSecret) == "" {
		return errZoomBindingIncomplete
	}

	return nil
}

type zoomTokens struct {
	mu    sync.Mutex
	token zoom.CachedToken
}

func (s *zoomTokens) LoadCachedToken(_ string) (zoom.CachedToken, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.token, nil
}

func (s *zoomTokens) StoreCachedToken(_ string, t zoom.CachedToken) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.token = t

	return nil
}

func NewZoomClients(config map[string]ZoomConfig) (map[string]ZoomClient, error) {
	out := map[string]ZoomClient{}

	for alias, c := range config {
		if err := c.Validate(); err != nil {
			return nil, err
		}

		client, err := zoom.NewClient(alias, zoom.Credentials{AccountID: c.AccountID, ClientID: c.ClientID, ClientSecret: c.ClientSecret}, &zoomTokens{})
		if err != nil {
			return nil, errZoomBindingInvalid
		}
		out[alias] = client
	}

	return out, nil
}
