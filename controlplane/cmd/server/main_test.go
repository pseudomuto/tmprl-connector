package main

import (
	"io"
	"testing"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/require"
)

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
