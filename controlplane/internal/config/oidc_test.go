package config_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/config"
)

func TestOIDCValidate(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	ca := filepath.Join(dir, "ca.pem")
	require.NoError(t, os.WriteFile(ca, []byte("x"), 0o600))
	missing := filepath.Join(dir, "missing")

	tests := []struct {
		name    string
		o       config.OIDC
		wantErr string // empty when valid
	}{
		{name: "no settings is valid", o: config.OIDC{}},
		{name: "a CA file is allowed", o: config.OIDC{CAFile: ca}},
		{
			name:    "a CA file must exist",
			o:       config.OIDC{CAFile: missing},
			wantErr: "caFile: file not found: " + missing,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := tt.o.Validate()

			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.EqualError(t, err, tt.wantErr)
		})
	}
}
