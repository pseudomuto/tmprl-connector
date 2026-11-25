package store_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"go.uber.org/fx"
	"go.uber.org/fx/fxtest"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/config"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store/storetest"
)

func TestModuleProvidesAnOpenStore(t *testing.T) {
	t.Parallel()

	url := storetest.NewDatabase(t)
	_, err := storetest.OpenStore(t, url).Migrate(t.Context())
	require.NoError(t, err)

	var s *store.Store
	app := fxtest.New(t,
		moduleWithURL(url),
		fx.Populate(&s),
	)
	app.RequireStart()
	t.Cleanup(app.RequireStop)

	require.NotNil(t, s)
	require.NoError(t, s.CheckSchema(t.Context()))
}

func TestModuleClosesTheStoreWhenTheAppStops(t *testing.T) {
	t.Parallel()

	var s *store.Store
	app := fxtest.New(t, moduleWithURL(storetest.NewDatabase(t)), fx.Populate(&s))
	app.RequireStart()
	app.RequireStop()

	// Not just any error: one that reached Postgres would mean the pool was
	// still open.
	require.ErrorContains(t, s.CheckSchema(t.Context()), "closed pool")
}

func TestModuleClosesTheStoreAfterItsDependentsStop(t *testing.T) {
	t.Parallel()

	url := storetest.NewDatabase(t)
	_, err := storetest.OpenStore(t, url).Migrate(t.Context())
	require.NoError(t, err)

	// A dependent that still needs the store while it stops, like a server
	// draining RPCs.
	var stopErr error
	app := fxtest.New(t,
		moduleWithURL(url),
		fx.Invoke(func(lc fx.Lifecycle, s *store.Store) {
			lc.Append(fx.StopHook(func(ctx context.Context) {
				stopErr = s.CheckSchema(ctx)
			}))
		}),
	)
	app.RequireStart()
	app.RequireStop()

	require.NoError(t, stopErr, "the store was closed before a dependent stopped")
}

func TestModuleFailsTheAppWhenTheDatabaseIsUnreachable(t *testing.T) {
	t.Parallel()

	var s *store.Store
	app := fx.New(
		fx.NopLogger,
		// Nothing listens on port 1; connect_timeout keeps the attempt short.
		moduleWithURL("postgres://tmprl@127.0.0.1:1/tmprl?sslmode=disable&connect_timeout=1"),
		fx.Populate(&s),
	)

	require.ErrorContains(t, app.Err(), "connecting to database")
	require.Nil(t, s)
}

// moduleWithURL adds store.Module with a config holding only databaseURL,
// the one setting the store reads.
func moduleWithURL(databaseURL string) fx.Option {
	return fx.Options(fx.Supply(&config.Config{DatabaseURL: databaseURL}), store.Module)
}
