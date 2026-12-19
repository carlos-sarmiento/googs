// Package serverconfig loads one strict, environment-independent configuration.
package serverconfig

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/carlos-sarmiento/nebartva/go/nebartvaresource"

	"go.yaml.in/yaml/v3"

	"github.com/carlos-sarmiento/googs/internal/browserauth"
	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/services/calendar"
	"github.com/carlos-sarmiento/googs/internal/services/gmail"
	"github.com/carlos-sarmiento/googs/internal/transfers"
)

type Config struct {
	Browser      browserauth.Config `yaml:"browser"`
	Listen       string             `yaml:"listen"`
	PublicOrigin string             `yaml:"public_origin"`
	Profile      string             `yaml:"profile"`
	// Nebartva is the block, validated by nebartvaresource.
	Nebartva    Nebartva                `yaml:"nebartva"`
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
		Timeout        Duration `yaml:"timeout"`
		MaxConcurrency int      `yaml:"max_concurrency"`
		MaxPerAccount  int      `yaml:"max_per_account"`
	} `yaml:"operations"`
	Transfers struct {
		MaxFileBytes      int64    `yaml:"max_file_bytes"`
		MaxTotalBytes     int64    `yaml:"max_total_bytes"`
		MaxOwnerBytes     int64    `yaml:"max_owner_bytes"`
		MaxActive         int      `yaml:"max_active"`
		MaxActivePerOwner int      `yaml:"max_active_per_owner"`
		MaxConcurrency    int      `yaml:"max_concurrency"`
		TTL               Duration `yaml:"ttl"`
		Timeout           Duration `yaml:"timeout"`
	} `yaml:"transfers"`
	Ledger struct {
		Retention  Duration `yaml:"retention"`
		MaxEntries int      `yaml:"max_entries"`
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
	c.MCP.MaxRequestBytes = 16 << 20
	c.MCP.MaxInlineResultBytes = 1 << 20
	c.Operations.Timeout = Duration(5 * time.Minute)
	c.Operations.MaxConcurrency = 8
	c.Operations.MaxPerAccount = 4
	l := transfers.DefaultLimits()
	c.Transfers.MaxFileBytes = l.MaxFile
	c.Transfers.MaxTotalBytes = l.MaxTotal
	c.Transfers.MaxOwnerBytes = l.MaxOwner
	c.Transfers.MaxActive = l.MaxActive
	c.Transfers.MaxActivePerOwner = l.MaxOwnerActive
	c.Transfers.MaxConcurrency = l.Concurrency
	c.Transfers.TTL = Duration(l.TTL)
	c.Transfers.Timeout = Duration(l.Timeout)
	c.Ledger.Retention = Duration(7 * 24 * time.Hour)
	c.Ledger.MaxEntries = 100000

	return c
}

var (
	errConfigTooLarge        = errors.New("configuration exceeds maximum size or could not be read")
	errUnknownConfigFields   = errors.New("invalid or unknown Googs configuration fields")
	errNotOneDocument        = errors.New("configuration must contain exactly one document")
	errNebartvaNotMapping    = errors.New("nebartva must be a mapping")
	errBrowserDirNotAbsolute = errors.New("browser.directory must be an absolute path")
	errRequiredSettings      = errors.New("listener, profile, accounts, and Nebartva credentials are required")
	errCalendarZoomAlias     = errors.New("calendar_zoom requires a configured account alias")
	errGmailTrackingAlias    = errors.New("gmail_tracking requires a configured account alias")
	errCredentialDirs        = errors.New("absolute credential/state directories and keyring configuration required")
	errRequestLimits         = errors.New("invalid request limits")
	errMCPLimits             = errors.New("invalid MCP limits")
	errTransferLimits        = errors.New("invalid transfer limits")
	errLedgerLimits          = errors.New("invalid mutation ledger limits")
)

func Load(path string) (Config, error) {
	c := Defaults()

	f, e := os.Open(path) //nolint:gosec // G304: the configuration path is chosen by the operator who starts the server.
	if e != nil {
		return c, fmt.Errorf("%w", e)
	}
	defer f.Close()

	data, e := io.ReadAll(io.LimitReader(f, (1<<20)+1))
	if e != nil || len(data) > 1<<20 {
		return c, errConfigTooLarge
	}
	d := yaml.NewDecoder(bytes.NewReader(data))
	d.KnownFields(true)

	if e = d.Decode(&c); e != nil {
		if invalid, ok := nebartvaresource.AsError(e); ok {
			return c, fmt.Errorf("%w", invalid)
		}

		return c, errUnknownConfigFields
	}

	var extra any
	if !errors.Is(d.Decode(&extra), io.EOF) {
		return c, errNotOneDocument
	}

	return c, c.Validate()
}

// DefaultServiceID is Googs's Nebartva service ID when nebartva.service_id
// is omitted.
const DefaultServiceID = "googs"

// Nebartva is the nebartva block: authority_url, service_id (default
// googs), service_token or service_token_file, validation_token or
// validation_token_file, and timeout (a duration, default 5s).
type Nebartva struct {
	*nebartvaresource.Config
}

func (n *Nebartva) UnmarshalYAML(node *yaml.Node) error {
	var raw map[string]any
	if err := node.Decode(&raw); err != nil || raw == nil {
		return errNebartvaNotMapping
	}

	if _, ok := raw["service_id"]; !ok {
		raw["service_id"] = DefaultServiceID
	}

	loaded, err := nebartvaresource.LoadConfig(raw)
	if err != nil {
		return fmt.Errorf("%w", err)
	}
	n.Config = loaded

	return nil
}

func (c Config) Validate() error {
	if !filepath.IsAbs(c.Browser.Directory) {
		return errBrowserDirNotAbsolute
	}

	if err := c.Browser.Validate(); err != nil {
		return fmt.Errorf("%w", err)
	}

	if c.Nebartva.Config == nil {
		return errRequiredSettings
	}

	for alias, zoom := range c.CalendarZoom {
		if _, ok := c.Accounts[alias]; !ok {
			return errCalendarZoomAlias
		}

		if err := zoom.Validate(); err != nil {
			return fmt.Errorf("%w", err)
		}
	}

	for alias, tracking := range c.GmailTracking {
		if _, ok := c.Accounts[alias]; !ok {
			return errGmailTrackingAlias
		}

		if err := tracking.Validate(); err != nil {
			return fmt.Errorf("%w", err)
		}
	}
	// The same check the browser CSRF and MCP Origin guards compare against, so
	// startup validation and those comparators agree on one exact spelling, and an
	// escaped or miscased origin is refused with the spelling to configure instead.
	if _, e := browserauth.CanonicalOrigin(c.PublicOrigin); e != nil {
		return fmt.Errorf("%w", e)
	}

	if c.Listen == "" || c.Profile == "" || len(c.Accounts) == 0 || c.Nebartva.ServiceToken.Value() == c.Nebartva.ValidationToken.Value() {
		return errRequiredSettings
	}

	if !filepath.IsAbs(c.Credentials.Directory) || !filepath.IsAbs(c.State.Directory) || (c.Credentials.Backend != "file" && c.Credentials.Backend != "keychain") || c.Credentials.Backend == "file" && c.Credentials.KeyringPassword == "" {
		return errCredentialDirs
	}

	if c.Operations.Timeout.D() < time.Second || c.Operations.Timeout.D() > 30*time.Minute || c.Operations.MaxConcurrency < 1 || c.Operations.MaxConcurrency > 64 || c.Operations.MaxPerAccount < 1 || c.Operations.MaxPerAccount > 16 || c.Operations.MaxPerAccount > c.Operations.MaxConcurrency {
		return errRequestLimits
	}

	if c.MCP.MaxRequestBytes < 1 || c.MCP.MaxRequestBytes > 16<<20 || c.MCP.MaxInlineResultBytes < 1024 || c.MCP.MaxInlineResultBytes > 16<<20 {
		return errMCPLimits
	}

	t := c.TransferLimits()
	if t.MaxFile < 1 || t.MaxFile > 64<<30 || t.MaxTotal < t.MaxFile || t.MaxOwner < t.MaxFile || t.MaxOwner > t.MaxTotal || t.MaxActive < 1 || t.MaxActive > 1024 || t.MaxOwnerActive < 1 || t.MaxOwnerActive > t.MaxActive || t.Concurrency < 1 || t.Concurrency > 8 || t.TTL < 5*time.Minute || t.TTL > 24*time.Hour || t.Timeout < time.Minute || t.Timeout > time.Hour {
		return errTransferLimits
	}

	if c.Ledger.Retention.D() < 7*24*time.Hour || c.Ledger.MaxEntries < 1 {
		return errLedgerLimits
	}

	return nil
}

func (c Config) TransferLimits() transfers.Limits {
	return transfers.Limits{MaxFile: c.Transfers.MaxFileBytes, MaxTotal: c.Transfers.MaxTotalBytes, MaxOwner: c.Transfers.MaxOwnerBytes, MaxActive: c.Transfers.MaxActive, MaxOwnerActive: c.Transfers.MaxActivePerOwner, Concurrency: c.Transfers.MaxConcurrency, TTL: c.Transfers.TTL.D(), Timeout: c.Transfers.Timeout.D()}
}
