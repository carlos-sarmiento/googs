package cmd

import (
	"context"
	"os"

	"github.com/carlos-sarmiento/googs/internal/app"
	"github.com/carlos-sarmiento/googs/internal/config"
	"github.com/carlos-sarmiento/googs/internal/secrets"
	"github.com/carlos-sarmiento/googs/internal/zoom"
)

func commandZoomStore(ctx context.Context) (*zoom.Store, error) {
	if runtime, ok := app.FromContext(ctx); ok {
		if err := configureRuntimeLayout(runtime, config.PathKindConfig); err != nil {
			return nil, err
		}
		store, err := zoom.NewStore(runtime.Layout, func() (secrets.SecretStore, error) {
			if runtime.Auth.OpenSecretStore != nil {
				return runtime.Auth.OpenSecretStore()
			}
			return openRuntimeSecretsRepository(runtime)
		}, os.LookupEnv)
		if err != nil {
			return nil, err
		}
		return store, nil
	}
	return nil, errRuntimeRequired
}
