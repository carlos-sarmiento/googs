package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/carlos-sarmiento/googs/internal/apitokens"
	"github.com/carlos-sarmiento/googs/internal/registry"
	"github.com/carlos-sarmiento/googs/internal/serverconfig"
	"github.com/carlos-sarmiento/googs/internal/services"
)

var (
	errAPITokenUsage       = errors.New("usage: googs api-token create --config FILE --name SERVICE --accounts ALIASES --actions TOOL_NAMES")
	errUnexpectedTokenArgs = errors.New("unexpected token arguments")
	errUnknownAccountAlias = errors.New("unknown account alias")
	errUnknownAction       = errors.New("unknown action")
)

// api-token is a local operator command, never an HTTP or MCP privilege.
// It is used to provision application secrets without a reusable admin API key.
func apiToken(args []string) error {
	if len(args) == 0 || args[0] != "create" {
		return errAPITokenUsage
	}
	f := flag.NewFlagSet("api-token create", flag.ContinueOnError)
	config := f.String("config", "/config/config.yaml", "server configuration")
	name := f.String("name", "", "service name")
	accounts := f.String("accounts", "", "comma separated account aliases")
	actions := f.String("actions", "", "comma separated exact tool names")
	if err := f.Parse(args[1:]); err != nil {
		return wrap(err)
	}
	if f.NArg() != 0 {
		return errUnexpectedTokenArgs
	}
	cfg, err := serverconfig.Load(*config)
	if err != nil {
		return wrap(err)
	}
	p := apitokens.Permissions{Accounts: strings.Split(*accounts, ","), Actions: strings.Split(*actions, ",")}
	for _, alias := range p.Accounts {
		if _, ok := cfg.Accounts[alias]; !ok {
			return errUnknownAccountAlias
		}
	}
	reg := registry.New()
	if err = services.Register(reg, nil, nil); err != nil {
		return wrap(err)
	}
	for _, action := range p.Actions {
		if _, ok := reg.Get(action); !ok && action != "files_prepare_upload" && action != "files_transfer_status" && action != "files_release_transfer" {
			return errUnknownAction
		}
	}
	store, err := apitokens.Open(filepath.Join(cfg.State.Directory, "api-tokens.db"))
	if err != nil {
		return wrap(err)
	}
	defer store.Close()
	token, secret, err := store.Create(context.Background(), *name, p, "local-operator")
	if err != nil {
		return wrap(err)
	}
	if err = json.NewEncoder(os.Stdout).Encode(map[string]any{"token": token, "secret": secret}); err != nil {
		return fmt.Errorf("token created, but could not print it: %w", err)
	}
	return nil
}
