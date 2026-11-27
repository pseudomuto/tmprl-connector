package dex_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/dex"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/dex/dextest"
	"github.com/pseudomuto/tmprl-connector/internal/identity/identitytest"
)

func TestDial(t *testing.T) {
	t.Parallel()

	t.Run("dials a supported Dex", func(t *testing.T) {
		t.Parallel()

		require.NotNil(t, dextest.NewClient(t))
	})

	t.Run("refuses an ignored connector that looks like an account's", func(t *testing.T) {
		t.Parallel()

		cfg := dextest.Config(t)
		cfg.IgnoredConnectors = []string{"local", "acme1.okta"}

		c, err := dex.Dial(t.Context(), cfg)
		if c != nil {
			_ = c.Close()
		}
		require.ErrorContains(t, err, "acme1.okta")
	})

	t.Run("refuses a client cert from another CA", func(t *testing.T) {
		t.Parallel()

		other := identitytest.NewRoot(t, "not the Dex API CA")
		cfg := dextest.Config(t)
		cfg.CertFile, cfg.KeyFile = identitytest.WriteKeyPair(t, t.TempDir(), "client",
			other.IssueClient(t, "tmprl-connector-api-controlplane"))

		c, err := dex.Dial(t.Context(), cfg)
		if c != nil {
			_ = c.Close()
		}
		require.Error(t, err)
	})
}

func TestCheckVersion(t *testing.T) {
	t.Parallel()

	tests := []struct {
		version string
		ok      bool
	}{
		{version: "v2.46.1", ok: true},
		{version: "v2.46.2", ok: true},
		{version: "v2.47.0", ok: true},
		{version: "v3.0.0", ok: true},
		{version: "v2.46.0"},
		{version: "v2.45.9"},
		{version: "v2.47.0-rc.1"},
		{version: "dev"},
		{version: ""},
		{version: "2.46.1"},
		{version: "v3"},
		{version: "v2.47"},
		{version: "v2.46.1+build.1"},
	}
	for _, tt := range tests {
		t.Run(tt.version, func(t *testing.T) {
			t.Parallel()

			err := dex.CheckVersion(tt.version)
			if tt.ok {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, dex.ErrUnsupportedVersion)
		})
	}
}
