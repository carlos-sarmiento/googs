// Package serverconfig loads one strict, environment-independent configuration.
package serverconfig

import (
	"bytes"
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/carlos-sarmiento/googs/internal/browserauth"
	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/services/calendar"
	"github.com/carlos-sarmiento/googs/internal/services/gmail"
	"github.com/carlos-sarmiento/googs/internal/transfers"
	"go.yaml.in/yaml/v3"
)

type Config struct {
	Browser      browserauth.Config `yaml:"browser"`
	Listen       string             `yaml:"listen"`
	PublicOrigin string             `yaml:"public_origin"`
	Profile      string             `yaml:"profile"`
	Nebartva     struct {
		ServiceID       string `yaml:"service_id"`
		AuthorityURL    string `yaml:"authority_url"`
		ServiceToken    string `yaml:"service_token"`
		ValidationToken string `yaml:"validation_token"`
		TimeoutSeconds  int    `yaml:"timeout_seconds"`
	} `yaml:"nebartva"`
	Accounts    map[string]core.Account `yaml:"accounts"`
	Credentials struct {
		Directory       string `yaml:"directory"`
		KeyringPassword string `yaml:"keyring_password"`
		Backend         string `yaml:"backend"`
	} `yaml:"credentials"`
	State struct {
		Directory string `yaml:"directory"`
	} `yaml:"state"`
	MCP struct {
		MaxRequestBytes      int64 `yaml:"max_request_bytes"`
		MaxInlineResultBytes int64 `yaml:"max_inline_result_bytes"`
	} `yaml:"mcp"`
	Operations struct {
		TimeoutSeconds int `yaml:"timeout_seconds"`
		MaxConcurrency int `yaml:"max_concurrency"`
		MaxPerAccount  int `yaml:"max_per_account"`
	} `yaml:"operations"`
	Transfers struct {
		MaxFileBytes      int64 `yaml:"max_file_bytes"`
		MaxTotalBytes     int64 `yaml:"max_total_bytes"`
		MaxOwnerBytes     int64 `yaml:"max_owner_bytes"`
		MaxActive         int   `yaml:"max_active"`
		MaxActivePerOwner int   `yaml:"max_active_per_owner"`
		MaxConcurrency    int   `yaml:"max_concurrency"`
		TTLSeconds        int   `yaml:"ttl_seconds"`
		TimeoutSeconds    int   `yaml:"timeout_seconds"`
	} `yaml:"transfers"`
	Ledger struct {
		RetentionSeconds int `yaml:"retention_seconds"`
		MaxEntries       int `yaml:"max_entries"`
	} `yaml:"ledger"`
	ProviderKeys  map[string]string               `yaml:"provider_keys"`
	GmailTracking map[string]gmail.TrackingConfig `yaml:"gmail_tracking"`
	CalendarZoom  map[string]calendar.ZoomConfig  `yaml:"calendar_zoom"`
}

func Defaults() Config {
	var c Config
	c.Listen = ":8080"
	c.Browser.Directory = "/app/ui"
	c.State.Directory = "/var/lib/googs"
	c.Credentials.Backend = "file"
	c.Nebartva.ServiceID = "googs"
	c.Nebartva.TimeoutSeconds = 5
	c.MCP.MaxRequestBytes = 16 << 20
	c.MCP.MaxInlineResultBytes = 1 << 20
	c.Operations.TimeoutSeconds = 300
	c.Operations.MaxConcurrency = 8
	c.Operations.MaxPerAccount = 4
	l := transfers.DefaultLimits()
	c.Transfers.MaxFileBytes = l.MaxFile
	c.Transfers.MaxTotalBytes = l.MaxTotal
	c.Transfers.MaxOwnerBytes = l.MaxOwner
	c.Transfers.MaxActive = l.MaxActive
	c.Transfers.MaxActivePerOwner = l.MaxOwnerActive
	c.Transfers.MaxConcurrency = l.Concurrency
	c.Transfers.TTLSeconds = int(l.TTL.Seconds())
	c.Transfers.TimeoutSeconds = int(l.Timeout.Seconds())
	c.Ledger.RetentionSeconds = 604800
	c.Ledger.MaxEntries = 100000
	return c
}
func Load(path string) (Config, error) {
	c := Defaults()
	f, e := os.Open(path)
	if e != nil {
		return c, e
	}
	defer f.Close()
	data, e := io.ReadAll(io.LimitReader(f, (1<<20)+1))
	if e != nil || len(data) > 1<<20 {
		return c, errors.New("configuration exceeds maximum size or could not be read")
	}
	d := yaml.NewDecoder(bytes.NewReader(data))
	d.KnownFields(true)
	if e = d.Decode(&c); e != nil {
		return c, errors.New("invalid or unknown Googs configuration fields")
	}
	var extra any
	if d.Decode(&extra) != io.EOF {
		return c, errors.New("configuration must contain exactly one document")
	}
	return c, c.Validate()
}

var serviceIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,127}$`)

func (c Config) Validate() error {
	if !filepath.IsAbs(c.Browser.Directory) {
		return errors.New("browser.directory must be an absolute path")
	}
	if err := c.Browser.Validate(); err != nil {
		return err
	}
	if !serviceIDPattern.MatchString(c.Nebartva.ServiceID) {
		return errors.New("nebartva.service_id must be a lowercase service audience identifier")
	}
	for alias, zoom := range c.CalendarZoom {
		if _, ok := c.Accounts[alias]; !ok {
			return errors.New("calendar_zoom requires a configured account alias")
		}
		if err := zoom.Validate(); err != nil {
			return err
		}
	}
	for alias, tracking := range c.GmailTracking {
		if _, ok := c.Accounts[alias]; !ok {
			return errors.New("gmail_tracking requires a configured account alias")
		}
		if err := tracking.Validate(); err != nil {
			return err
		}
	}
	u, e := url.Parse(c.PublicOrigin)
	if e != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return errors.New("public_origin must be an HTTPS origin")
	}
	if c.Listen == "" || c.Profile == "" || len(c.Accounts) == 0 || c.Nebartva.AuthorityURL == "" || c.Nebartva.ServiceToken == "" || len(c.Nebartva.ValidationToken) < 32 {
		return errors.New("listener, profile, accounts, and Nebartva credentials are required")
	}
	if !filepath.IsAbs(c.Credentials.Directory) || !filepath.IsAbs(c.State.Directory) || (c.Credentials.Backend != "file" && c.Credentials.Backend != "keychain") || c.Credentials.Backend == "file" && c.Credentials.KeyringPassword == "" {
		return errors.New("absolute credential/state directories and keyring configuration required")
	}
	if c.Nebartva.TimeoutSeconds < 1 || c.Nebartva.TimeoutSeconds > 30 || c.Operations.TimeoutSeconds < 1 || c.Operations.TimeoutSeconds > 1800 || c.Operations.MaxConcurrency < 1 || c.Operations.MaxConcurrency > 64 || c.Operations.MaxPerAccount < 1 || c.Operations.MaxPerAccount > 16 || c.Operations.MaxPerAccount > c.Operations.MaxConcurrency {
		return errors.New("invalid request limits")
	}
	if c.MCP.MaxRequestBytes < 1 || c.MCP.MaxRequestBytes > 16<<20 || c.MCP.MaxInlineResultBytes < 1024 || c.MCP.MaxInlineResultBytes > 16<<20 {
		return errors.New("invalid MCP limits")
	}
	t := c.TransferLimits()
	if t.MaxFile < 1 || t.MaxFile > 64<<30 || t.MaxTotal < t.MaxFile || t.MaxOwner < t.MaxFile || t.MaxOwner > t.MaxTotal || t.MaxActive < 1 || t.MaxActive > 1024 || t.MaxOwnerActive < 1 || t.MaxOwnerActive > t.MaxActive || t.Concurrency < 1 || t.Concurrency > 8 || t.TTL < 5*time.Minute || t.TTL > 24*time.Hour || t.Timeout < time.Minute || t.Timeout > time.Hour {
		return errors.New("invalid transfer limits")
	}
	if c.Ledger.RetentionSeconds < 604800 || c.Ledger.MaxEntries < 1 {
		return errors.New("invalid mutation ledger limits")
	}
	return nil
}
func (c Config) TransferLimits() transfers.Limits {
	return transfers.Limits{MaxFile: c.Transfers.MaxFileBytes, MaxTotal: c.Transfers.MaxTotalBytes, MaxOwner: c.Transfers.MaxOwnerBytes, MaxActive: c.Transfers.MaxActive, MaxOwnerActive: c.Transfers.MaxActivePerOwner, Concurrency: c.Transfers.MaxConcurrency, TTL: time.Duration(c.Transfers.TTLSeconds) * time.Second, Timeout: time.Duration(c.Transfers.TimeoutSeconds) * time.Second}
}
