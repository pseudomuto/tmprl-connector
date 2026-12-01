package roots_test

import (
	"crypto/x509"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/ctl/internal/roots"
	"github.com/pseudomuto/tmprl-connector/internal/identity/identitytest"
)

func TestPool(t *testing.T) {
	t.Parallel()

	root := identitytest.NewRoot(t, "root")
	leaf := root.IssueServer(t).Leaf
	verify := func(pool *x509.CertPool) error {
		_, err := leaf.Verify(x509.VerifyOptions{Roots: pool, DNSName: "localhost"})
		return err
	}

	t.Run("no CA file is the system roots alone", func(t *testing.T) {
		t.Parallel()
		pool, err := roots.Pool("")
		require.NoError(t, err)

		system, err := x509.SystemCertPool()
		require.NoError(t, err)
		require.True(t, system.Equal(pool))
		require.Error(t, verify(pool))
	})

	t.Run("a CA file's certificates are trusted", func(t *testing.T) {
		t.Parallel()
		caFile := filepath.Join(t.TempDir(), "ca.pem")
		identitytest.WriteCAs(t, caFile, root)

		pool, err := roots.Pool(caFile)
		require.NoError(t, err)
		require.NoError(t, verify(pool))
	})

	t.Run("a missing CA file is an error naming it", func(t *testing.T) {
		t.Parallel()
		caFile := filepath.Join(t.TempDir(), "nope.pem")

		_, err := roots.Pool(caFile)
		require.ErrorIs(t, err, os.ErrNotExist)
		require.ErrorContains(t, err, caFile)
	})

	t.Run("a CA file without certificates is an error naming it", func(t *testing.T) {
		t.Parallel()
		caFile := filepath.Join(t.TempDir(), "ca.pem")
		require.NoError(t, os.WriteFile(caFile, []byte("not a certificate"), 0o600))

		_, err := roots.Pool(caFile)
		require.ErrorContains(t, err, caFile)
		require.ErrorContains(t, err, "no PEM certificates")
	})
}
