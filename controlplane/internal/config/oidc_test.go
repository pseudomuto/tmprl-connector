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
	issuers := filepath.Join(dir, "issuers.yaml")
	ca := filepath.Join(dir, "ca.pem")
	for _, f := range []string{issuers, ca} {
		require.NoError(t, os.WriteFile(f, []byte("x"), 0o600))
	}
	missing := filepath.Join(dir, "missing")

	tests := []struct {
		name    string
		o       config.OIDC
		wantErr string // empty when valid
	}{
		{name: "an issuers file alone is valid", o: config.OIDC{IssuersFile: issuers}},
		{name: "a CA file is allowed", o: config.OIDC{IssuersFile: issuers, CAFile: ca}},
		{name: "the issuers file is required", o: config.OIDC{}, wantErr: "issuersFile: is required"},
		{
			name:    "the issuers file must exist",
			o:       config.OIDC{IssuersFile: missing},
			wantErr: "issuersFile: file not found: " + missing,
		},
		{
			name:    "a CA file must exist",
			o:       config.OIDC{IssuersFile: issuers, CAFile: missing},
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
