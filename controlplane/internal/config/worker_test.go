package config_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"go.uber.org/fx"
	"go.uber.org/fx/fxtest"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/config"
	"github.com/pseudomuto/tmprl-connector/internal/temporal"
)

const workerDoc = `databaseUrl: postgres://worker
health:
  addr: 127.0.0.1:9000
temporal:
  hostPort: temporal:7233
  namespace: tmprl
`

func TestLoadWorker(t *testing.T) {
	t.Parallel()

	t.Run("a complete file loads", func(t *testing.T) {
		t.Parallel()

		got, err := config.LoadWorker(strings.NewReader(workerDoc))

		require.NoError(t, err)
		require.Equal(t, &config.Worker{
			DatabaseURL: "postgres://worker",
			Health:      config.Listener{Addr: "127.0.0.1:9000"},
			Temporal:    temporal.Config{HostPort: "temporal:7233", Namespace: "tmprl"},
		}, got)
	})

	t.Run("the health address defaults", func(t *testing.T) {
		t.Parallel()

		doc := strings.Replace(workerDoc, "health:\n  addr: 127.0.0.1:9000\n", "", 1)

		got, err := config.LoadWorker(strings.NewReader(doc))

		require.NoError(t, err)
		require.Equal(t, config.DefaultHealthAddr, got.Health.Addr)
	})

	for _, key := range []string{"issuingCA: {}", "dex: {}", "addr: :8443"} {
		t.Run("the server key "+key+" is an unknown key", func(t *testing.T) {
			t.Parallel()

			_, err := config.LoadWorker(strings.NewReader(workerDoc + key + "\n"))

			require.ErrorContains(t, err, "unknown field")
		})
	}

	t.Run("an invalid temporal block names the key", func(t *testing.T) {
		t.Parallel()

		doc := strings.Replace(workerDoc, "  hostPort: temporal:7233\n", "", 1)

		_, err := config.LoadWorker(strings.NewReader(doc))

		require.ErrorContains(t, err, "temporal.hostPort")
	})
}

func TestLoadWorkerReadsTheDatabaseURLFromTheEnvironment(t *testing.T) {
	// Not parallel: t.Setenv changes the whole process's environment.
	t.Setenv("DATABASE_URL", "postgres://from-env")

	doc := strings.Replace(workerDoc, "databaseUrl: postgres://worker\n", "", 1)
	got, err := config.LoadWorker(strings.NewReader(doc))

	require.NoError(t, err)
	require.Equal(t, "postgres://from-env", got.DatabaseURL)
}

func TestLoadWorkerRequiresADatabaseURL(t *testing.T) {
	// Not parallel: the shell must not supply DATABASE_URL.
	t.Setenv("DATABASE_URL", "")

	doc := strings.Replace(workerDoc, "databaseUrl: postgres://worker\n", "", 1)
	_, err := config.LoadWorker(strings.NewReader(doc))

	require.ErrorContains(t, err, "databaseUrl: is required")
}

func TestLoadWorkerFile(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "worker.yaml")
	require.NoError(t, os.WriteFile(path, []byte(workerDoc), 0o600))

	got, err := config.LoadWorkerFile(path)
	require.NoError(t, err)
	require.Equal(t, "postgres://worker", got.DatabaseURL)

	_, err = config.LoadWorkerFile(filepath.Join(t.TempDir(), "missing.yaml"))
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestWorkerFromFileProvidesTheConfigAndDatabaseURL(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "worker.yaml")
	require.NoError(t, os.WriteFile(path, []byte(workerDoc), 0o600))

	var (
		got *config.Worker
		url config.DatabaseURL
	)
	fxtest.New(t, config.WorkerFromFile(path), fx.Populate(&got, &url)).RequireStart().RequireStop()

	require.Equal(t, "postgres://worker", got.DatabaseURL)
	require.Equal(t, config.DatabaseURL("postgres://worker"), url)
}

func TestFromFileProvidesTheDatabaseURL(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(path, []byte(minimalConfig(t)), 0o600))

	var url config.DatabaseURL
	fxtest.New(t, config.FromFile(path), fx.Populate(&url)).RequireStart().RequireStop()

	require.Equal(t, config.DatabaseURL("postgres://x"), url)
}
