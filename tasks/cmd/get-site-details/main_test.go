// This test is package main, not an external _test package: run is
// unexported, and no other package can import a main package.
package main

import (
	"io"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRun(t *testing.T) {
	t.Parallel()

	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	t.Run("an unknown flag is a returned error", func(t *testing.T) {
		t.Parallel()

		// Flags are parsed first, so this never reaches the network or the
		// filesystem.
		err := run(log, []string{"--bogus"})
		require.ErrorContains(t, err, "parsing flags")
	})

	t.Run("a missing window is a returned error", func(t *testing.T) {
		t.Parallel()

		err := run(log, nil)
		require.ErrorContains(t, err, "--window is required")
	})
}
