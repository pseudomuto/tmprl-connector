package worker_test

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/go-logr/logr/testr"
	"github.com/stretchr/testify/require"
	"go.uber.org/fx"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/app"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/config"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store/storetest"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/worker"
	"github.com/pseudomuto/tmprl-connector/internal/temporal"
)

// closedPort is where nothing listens, so Temporal is unreachable.
const closedPort = "127.0.0.1:1"

func TestMain(m *testing.M) {
	os.Exit(storetest.Run(m))
}

func TestModuleChecksTemporalAfterTheSchema(t *testing.T) {
	t.Parallel()

	t.Run("a migrated database and an unreachable Temporal fails naming the host port", func(t *testing.T) {
		t.Parallel()

		url := storetest.NewDatabase(t)
		_, err := storetest.OpenStore(t, url).Migrate(t.Context())
		require.NoError(t, err)

		err = runWorker(t, url)

		require.ErrorContains(t, err, closedPort)
		require.NotContains(t, err.Error(), "schema")
	})

	t.Run("an unmigrated database fails naming the schema before Temporal is contacted", func(t *testing.T) {
		t.Parallel()

		err := runWorker(t, storetest.NewDatabase(t))

		require.ErrorContains(t, err, "schema")
		require.NotContains(t, err.Error(), closedPort)
	})
}

// runWorker runs the worker module against the database at url and a
// Temporal frontend nobody listens on, with a context that ends on its own.
func runWorker(t *testing.T, url string) error {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()

	cfg := &config.Worker{
		DatabaseURL: url,
		Health:      config.Listener{Addr: "127.0.0.1:0"},
		Temporal:    temporal.Config{HostPort: closedPort, Namespace: "tmprl"},
	}

	return app.Run(app.Options{
		Context: ctx,
		Config:  fx.Options(fx.Supply(cfg), fx.Supply(config.DatabaseURL(url))),
		Logger:  testr.New(t),
		Store:   store.Module,
	}, worker.Module)
}
