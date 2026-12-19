package accounts

import (
	"context"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/carlos-sarmiento/googs/internal/config"
	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/oauthclient"
	"github.com/carlos-sarmiento/googs/internal/secrets"
)

func TestEncryptedClientCredentialsStartup(t *testing.T) {
	for _, mode := range []string{"encrypted", "legacy", "missing", "empty"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			layout := config.Layout{ConfigDir: filepath.Join(root, "config"), DataDir: filepath.Join(root, "data"), StateDir: filepath.Join(root, "state"), ExplicitData: true}

			store, err := secrets.Open(secrets.OpenOptions{Layout: layout, Config: config.NewConfigStore(layout), Backend: "file", Password: "synthetic-password", PasswordSet: true, GOOS: runtime.GOOS, OpenTimeout: time.Second, LockTimeout: time.Second})
			if err != nil {
				t.Fatal(err)
			}

			account := core.Account{Subject: "123", Client: "googs-mcp", Selector: "synthetic@example.invalid"}
			if err = store.SetToken(account.Client, account.Selector, secrets.Token{Subject: account.Subject, Email: account.Selector, RefreshToken: "synthetic-refresh"}); err != nil {
				t.Fatal(err)
			}
			files := config.NewClientCredentialsStore(layout)

			credentials, err := oauthclient.NewCredentialsStore(files, store)
			if err != nil {
				t.Fatal(err)
			}

			if err = credentials.Write(account.Client, config.ClientCredentials{ClientID: "synthetic-id", ClientSecret: "synthetic-secret"}, mode == "legacy"); err != nil {
				t.Fatal(err)
			}

			key, err := oauthclient.ClientSecretKey(account.Client)
			if err != nil {
				t.Fatal(err)
			}

			if mode == "missing" {
				if err = store.DeleteSecret(key); err != nil {
					t.Fatal(err)
				}
			}

			if mode == "empty" {
				if err = store.SetSecret(key, []byte(" ")); err != nil {
					t.Fatal(err)
				}
			}

			_, err = New(context.Background(), map[string]core.Account{"personal": account}, store, credentials)
			if mode == "missing" || mode == "empty" {
				if err == nil || err.Error() != "Google OAuth client credentials unavailable" {
					t.Fatalf("expected sanitized startup failure, got %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}

			metadata, err := files.ReadMetadata(account.Client)
			if err != nil {
				t.Fatal(err)
			}

			if mode != "legacy" && metadata.ClientSecret != "" {
				t.Fatal("encrypted secret was copied into metadata")
			}
		})
	}
}
