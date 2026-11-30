package config_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/config"
)

func TestIssuingCAValidate(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	cert := filepath.Join(dir, "tls.crt")
	key := filepath.Join(dir, "tls.key")
	for _, f := range []string{cert, key} {
		require.NoError(t, os.WriteFile(f, []byte("pem"), 0o600))
	}
	missing := filepath.Join(dir, "missing")

	tests := []struct {
		name    string
		ca      config.IssuingCA
		wantErr string // empty when valid
	}{
		{name: "a CA cert and key are valid", ca: config.IssuingCA{CACert: cert, CAKey: key}},
		{
			name: "a cert lifetime is allowed",
			ca:   config.IssuingCA{CACert: cert, CAKey: key, CertLifetime: time.Hour},
		},
		{
			name:    "the CA cert and key are required",
			ca:      config.IssuingCA{},
			wantErr: "caCert: is required\ncaKey: is required",
		},
		{
			name:    "the CA files must exist",
			ca:      config.IssuingCA{CACert: missing, CAKey: missing},
			wantErr: "caCert: file not found: " + missing + "\ncaKey: file not found: " + missing,
		},
		{
			name:    "a negative cert lifetime is invalid",
			ca:      config.IssuingCA{CACert: cert, CAKey: key, CertLifetime: -time.Second},
			wantErr: "certLifetime: not greater than or equal to 0s",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := tt.ca.Validate()

			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.EqualError(t, err, tt.wantErr)
		})
	}
}
