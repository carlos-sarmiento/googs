// Command googs serves the native MCP and local operator authentication tools.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"syscall"
	"time"

	"github.com/carlos-sarmiento/nebartva/go/nebartvaresource"

	"github.com/carlos-sarmiento/googs/internal/accounts"
	"github.com/carlos-sarmiento/googs/internal/apitokens"
	"github.com/carlos-sarmiento/googs/internal/browserauth"
	"github.com/carlos-sarmiento/googs/internal/buildversion"
	legacy "github.com/carlos-sarmiento/googs/internal/cmd"
	"github.com/carlos-sarmiento/googs/internal/config"
	"github.com/carlos-sarmiento/googs/internal/filelock"
	"github.com/carlos-sarmiento/googs/internal/ledger"
	"github.com/carlos-sarmiento/googs/internal/mcpserver"
	"github.com/carlos-sarmiento/googs/internal/nebartva"
	"github.com/carlos-sarmiento/googs/internal/oauthclient"
	"github.com/carlos-sarmiento/googs/internal/registry"
	"github.com/carlos-sarmiento/googs/internal/secrets"
	"github.com/carlos-sarmiento/googs/internal/serverconfig"
	"github.com/carlos-sarmiento/googs/internal/services"
	"github.com/carlos-sarmiento/googs/internal/transfers"
)

var (
	errUsage                 = errors.New("usage: googs serve --config FILE | auth ... | coverage [--check] | api-token create ... | version")
	errUnexpectedServerArgs  = errors.New("unexpected server arguments")
	errUnknownCommand        = errors.New("unknown command")
	errCredentialStore       = errors.New("unable to open Google credential store")
	errClientCredentialStore = errors.New("unable to open Google OAuth client credential store")
)

// wrap returns err wrapped with %w so the text printed to stderr stays
// identical; nil stays nil.
func wrap(err error) error {
	if err == nil {
		return nil
	}

	return fmt.Errorf("%w", err)
}

func main() {
	if e := run(os.Args[1:]); e != nil {
		fmt.Fprintln(os.Stderr, e)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return errUsage
	}
	switch args[0] {
	case "api-token":
		return apiToken(args[1:])
	case "coverage":
		return coverage(args[1:])
	case "version":
		fmt.Println("googs v" + buildversion.Version)
		return nil
	case "auth":
		return wrap(legacy.Execute(args))
	case "serve":
		flags := flag.NewFlagSet("serve", flag.ContinueOnError)
		path := flags.String("config", "/config/config.yaml", "strict service configuration")
		if e := flags.Parse(args[1:]); e != nil {
			return wrap(e)
		}
		if flags.NArg() != 0 {
			return errUnexpectedServerArgs
		}
		return serve(*path)
	default:
		return errUnknownCommand
	}
}

func serve(path string) error {
	cfg, e := serverconfig.Load(path)
	if e != nil {
		return wrap(e)
	}
	if e = os.MkdirAll(cfg.State.Directory, 0o700); e != nil {
		return wrap(e)
	}
	return wrap(filelock.Shared(filepath.Join(cfg.State.Directory, "server.lock"), time.Second).WithExclusive(func() error { return serveConfig(cfg) }))
}

func serveConfig(cfg serverconfig.Config) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	// Explicit layout prevents process environment from selecting another account
	// store. The existing on-disk gogcli credential format is retained initially.
	resolver := config.NewResolver(config.Env{HomeOverride: cfg.Credentials.Directory}, config.UserDirs{GOOS: runtime.GOOS, HomeDir: func() (string, error) { return cfg.Credentials.Directory, nil }})
	layout, e := resolver.Resolve(config.PathKindConfig, config.PathKindData, config.PathKindState, config.PathKindCache)
	if e != nil {
		return wrap(e)
	}
	store, e := secrets.Open(secrets.OpenOptions{Layout: layout, Config: config.NewConfigStore(layout), Backend: cfg.Credentials.Backend, Password: cfg.Credentials.KeyringPassword, PasswordSet: true, GOOS: runtime.GOOS, IsTTY: false, OpenTimeout: 5 * time.Second, LockTimeout: 5 * time.Second})
	if e != nil {
		return errCredentialStore
	}
	credentials, e := oauthclient.NewCredentialsStore(config.NewClientCredentialsStore(layout), store)
	if e != nil {
		return errClientCredentialStore
	}
	manager, e := accounts.New(ctx, cfg.Accounts, store, credentials)
	if e != nil {
		return wrap(e)
	}
	authority := nebartva.New(cfg.Nebartva.Config)
	files, e := transfers.OpenForShared(filepath.Join(cfg.State.Directory, "transfers"), cfg.PublicOrigin, cfg.TransferLimits())
	if e != nil {
		return wrap(e)
	}
	defer files.Close()
	mutations, e := ledger.Open(filepath.Join(cfg.State.Directory, "mutations.db"), cfg.Ledger.Retention.D(), cfg.Ledger.MaxEntries)
	if e != nil {
		return wrap(e)
	}
	defer mutations.Close()
	reg := registry.New()
	if e = services.Register(reg, manager, files, services.Options{ProviderKeys: cfg.ProviderKeys, StateDirectory: cfg.State.Directory, GmailTracking: cfg.GmailTracking, CalendarZoom: cfg.CalendarZoom}); e != nil {
		return wrap(e)
	}
	if e = files.EnableShared(reg, manager.Accounts(), cfg.Profile, cfg.Nebartva.ServiceID); e != nil {
		return wrap(e)
	}
	if e = mcpserver.RegisterTransfers(reg, files); e != nil {
		return wrap(e)
	}
	tokens, e := apitokens.Open(filepath.Join(cfg.State.Directory, "api-tokens.db"))
	if e != nil {
		return wrap(e)
	}
	defer tokens.Close()
	browser, e := browserauth.New(cfg.Browser, cfg.PublicOrigin)
	if e != nil {
		return wrap(e)
	}
	app := &mcpserver.Server{Tokens: tokens, Browser: browser, UI: http.FileServer(http.Dir(cfg.Browser.Directory)), Registry: reg, Accounts: manager.Accounts(), Authority: authority, Profile: cfg.Profile, PublicOrigin: cfg.PublicOrigin, TrustedProxyIPs: cfg.Browser.TrustedProxyIPs, Transfers: files, Ledger: mutations, MaxRequest: cfg.MCP.MaxRequestBytes, MaxResult: cfg.MCP.MaxInlineResultBytes, Timeout: cfg.Operations.Timeout.D(), TransferTimeout: cfg.Transfers.Timeout.D(), Concurrency: cfg.Operations.MaxConcurrency, PerAccount: cfg.Operations.MaxPerAccount}
	if e = app.Init(); e != nil {
		return wrap(e)
	}
	capabilities := map[string]bool{}
	for _, d := range reg.List() {
		if d.Product != "files" {
			capabilities["googs."+d.Product+"."+d.Effect] = true
		}
	}
	callback := nebartvaresource.ValidationHandler(cfg.Nebartva.Config, nebartva.ValidationPolicy(cfg.Profile, manager.Accounts(), capabilities))
	// Googs keeps no grant cache (every request is checked online), so a
	// well-formed revocation is acknowledged without a hook.
	handler := routes(callback, nebartvaresource.RevocationHandler(cfg.Nebartva.Config, nil), app)
	server := newHTTPServer(cfg.Listen, handler)
	done := make(chan error, 1)
	go func() { done <- server.ListenAndServe() }()
	select {
	case e = <-done:
		if errors.Is(e, http.ErrServerClosed) {
			return nil
		}
		return e
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if e = server.Shutdown(shutdown); e != nil {
			_ = server.Close()
		}
		return wrap(e)
	}
}

// Nebartva callback paths.
const (
	validationPath = "/.well-known/nebartva/validate"
	revocationPath = "/.well-known/nebartva/revocations"
)

// routes sends the exact Nebartva callback paths to their bearer-checked
// handlers ahead of the application, so no browser, API-token, or attestation
// middleware applies to them. Every other path, including the rest of
// /.well-known/, reaches the application unchanged.
func routes(callback, revocations, app http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case validationPath:
			callback.ServeHTTP(w, r)
		case revocationPath:
			revocations.ServeHTTP(w, r)
		default:
			app.ServeHTTP(w, r)
		}
	})
}

// newHTTPServer admits a 64 KiB request head, enough for a relayed
// Nebartva-Request attestation of up to nebartva.MaxAttestationBytes (32 KiB)
// alongside ordinary headers.
func newHTTPServer(addr string, handler http.Handler) *http.Server {
	return &http.Server{Addr: addr, Handler: handler, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 64 << 10}
}
