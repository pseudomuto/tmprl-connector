package config_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"go.uber.org/fx"
	"go.uber.org/fx/fxtest"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/config"
	"github.com/pseudomuto/tmprl-connector/internal/temporal"
)

func TestFromFileProvidesTheLoadedConfig(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "config.yaml")
	doc := minimalConfig(t)
	require.NoError(t, os.WriteFile(path, []byte(doc), 0o600))

	var got *config.Config
	fxtest.New(t, config.FromFile(path), fx.Populate(&got)).RequireStart().RequireStop()

	require.Equal(t, &config.Config{
		Listener:    config.Listener{Addr: ":8443"},
		DatabaseURL: "postgres://x",
		Health:      config.Listener{Addr: config.DefaultHealthAddr},
		Auth:        validAuth(),
		Dex:         validDex(t),
		Temporal:    temporal.Config{HostPort: "temporal:7233", Namespace: "tmprl"},
	}, got)
}

func TestFromFileFailsTheAppOnABadFile(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	typo := filepath.Join(dir, "typo.yaml")
	require.NoError(t, os.WriteFile(typo, []byte("databaseURL: postgres://x\n"), 0o600))
	missing := filepath.Join(dir, "missing.yaml")
	invalid := filepath.Join(dir, "invalid.yaml")
	require.NoError(t, os.WriteFile(invalid, []byte("addr: :8443\n"), 0o600))
	retired := filepath.Join(dir, "retired.yaml")
	require.NoError(t, os.WriteFile(retired, []byte(minimalConfig(t)+"oidc:\n  issuersFile: issuers.yaml\n"), 0o600))

	tests := []struct {
		name    string
		path    string
		wantIs  error  // when set, the error must wrap it
		wantMsg string // a substring the error must contain
	}{
		{name: "a missing file", path: missing, wantIs: fs.ErrNotExist, wantMsg: missing},
		{name: "an unknown key", path: typo, wantMsg: `unknown field "databaseURL"`},
		{name: "an invalid config", path: invalid, wantMsg: "databaseUrl: is required"},
		{
			name:    "the retired issuersFile key",
			path:    retired,
			wantMsg: "oidc.issuersFile: was removed: identity providers now live in the Dex broker",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var got *config.Config
			err := fx.New(fx.NopLogger, config.FromFile(tt.path), fx.Populate(&got)).Err()

			require.Nil(t, got)
			require.ErrorContains(t, err, tt.wantMsg)
			if tt.wantIs != nil {
				require.ErrorIs(t, err, tt.wantIs)
			}
		})
	}
}
