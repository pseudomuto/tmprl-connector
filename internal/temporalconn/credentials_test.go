package temporalconn_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/internal/temporalconn"
)

func TestDirCredentials(t *testing.T) {
	t.Parallel()

	t.Run("no directory means nothing is set", func(t *testing.T) {
		t.Parallel()

		_, ok, err := temporalconn.DirCredentials("")("token")
		require.NoError(t, err)
		require.False(t, ok)
	})

	t.Run("a missing file isn't set", func(t *testing.T) {
		t.Parallel()

		_, ok, err := temporalconn.DirCredentials(t.TempDir())("token")
		require.NoError(t, err)
		require.False(t, ok)
	})

	t.Run("a present file returns its contents", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "token"), []byte("s3cret"), 0o600))

		got, ok, err := temporalconn.DirCredentials(dir)("token")
		require.NoError(t, err)
		require.True(t, ok)
		require.Equal(t, []byte("s3cret"), got)
	})

	t.Run("an unreadable file is an error", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		require.NoError(t, os.Mkdir(filepath.Join(dir, "token"), 0o700))

		_, _, err := temporalconn.DirCredentials(dir)("token")
		require.ErrorContains(t, err, "reading token")
	})
}

func TestMapCredentials(t *testing.T) {
	t.Parallel()

	t.Run("a present key returns its bytes", func(t *testing.T) {
		t.Parallel()

		got, ok, err := temporalconn.MapCredentials(map[string][]byte{"token": []byte("s3cret")})("token")
		require.NoError(t, err)
		require.True(t, ok)
		require.Equal(t, []byte("s3cret"), got)
	})

	t.Run("a missing key isn't set", func(t *testing.T) {
		t.Parallel()

		_, ok, err := temporalconn.MapCredentials(map[string][]byte{"ca.crt": []byte("x")})("token")
		require.NoError(t, err)
		require.False(t, ok)
	})

	t.Run("a present key with an empty value is set, like an empty file", func(t *testing.T) {
		t.Parallel()

		got, ok, err := temporalconn.MapCredentials(map[string][]byte{"token": {}})("token")
		require.NoError(t, err)
		require.True(t, ok)
		require.Empty(t, got)
	})

	t.Run("a nil map means nothing is set", func(t *testing.T) {
		t.Parallel()

		_, ok, err := temporalconn.MapCredentials(nil)("token")
		require.NoError(t, err)
		require.False(t, ok)
	})
}
