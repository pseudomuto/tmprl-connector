package main

import (
	"io"
	"os"
	"testing"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store/storetest"
)

func TestMain(m *testing.M) {
	os.Exit(storetest.Run(m))
}

// runCommand runs the command with args, discarding its help output.
func runCommand(t *testing.T, args ...string) error {
	t.Helper()

	var log logr.Logger
	cmd := newCommand(&log)
	cmd.Writer = io.Discard
	cmd.ErrWriter = io.Discard

	return cmd.Run(t.Context(), append([]string{"controlplane"}, args...))
}

func TestMigrateRequiresADatabaseURL(t *testing.T) {
	t.Setenv("DATABASE_URL", "")

	err := runCommand(t, "migrate", "status")

	require.ErrorContains(t, err, "--database-url")
}

func TestServeRequiresAConfigFile(t *testing.T) {
	t.Parallel()

	err := runCommand(t, "serve")

	require.ErrorContains(t, err, "config")
}

func TestUnknownMigrateCommandFails(t *testing.T) {
	t.Parallel()

	err := runCommand(t, "--database-url", "postgres://x", "migrate", "sideways")

	require.Error(t, err)
	require.NotContains(t, err.Error(), "unable to open database")
}

func TestZapFlagsComeBeforeTheSubcommand(t *testing.T) {
	t.Setenv("DATABASE_URL", "")

	err := runCommand(t, "--zap-log-level=debug", "migrate", "status")

	require.ErrorContains(t, err, "--database-url")
}

func TestBootstrapRequiresAnAdminClaim(t *testing.T) {
	t.Parallel()

	err := runCommand(t, "--database-url", "postgres://x", "bootstrap",
		"--platform-issuer", "https://idp.example.com",
		"--platform-audience", "tmprl")

	require.ErrorContains(t, err, "--platform-admin-claim")
}

func TestBootstrapRejectsAMalformedClaim(t *testing.T) {
	t.Parallel()

	for _, claim := range []string{"groups", "=admins", "groups="} {
		t.Run("rejects "+claim, func(t *testing.T) {
			t.Parallel()

			err := runCommand(t, "--database-url", "postgres://x", "bootstrap",
				"--platform-issuer", "https://idp.example.com",
				"--platform-audience", "tmprl",
				"--platform-admin-claim", claim)

			require.ErrorContains(t, err, "name=value")
		})
	}
}

func TestBootstrapIsIdempotent(t *testing.T) {
	t.Parallel()

	url := storetest.NewDatabase(t)
	st := storetest.OpenStore(t, url)
	_, err := st.Migrate(t.Context())
	require.NoError(t, err)

	args := []string{"--database-url", url, "bootstrap",
		"--platform-issuer", "https://idp.example.com",
		"--platform-audience", "tmprl",
		"--platform-admin-claim", "groups=platform-admins"}

	require.NoError(t, runCommand(t, args...))
	require.NoError(t, runCommand(t, args...))
	require.NoError(t, st.CheckBootstrapped(t.Context()))
}
