package temporal_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/internal/temporal"
)

func TestConfigValidate(t *testing.T) {
	t.Parallel()

	file := filepath.Join(t.TempDir(), "f")
	require.NoError(t, os.WriteFile(file, []byte("x"), 0o600))
	missing := filepath.Join(t.TempDir(), "missing")

	base := func(mutate func(*temporal.Config)) temporal.Config {
		c := temporal.Config{HostPort: "temporal:7233", Namespace: "default"}
		if mutate != nil {
			mutate(&c)
		}

		return c
	}

	tests := []struct {
		name    string
		cfg     temporal.Config
		wantErr string
	}{
		{"plaintext is valid", base(nil), ""},
		{"mTLS is valid", base(func(c *temporal.Config) {
			c.TLS = temporal.TLSConfig{Enabled: true, CAFile: file, CertFile: file, KeyFile: file, ServerName: "x"}
		}), ""},
		{"an API key with TLS is valid", base(func(c *temporal.Config) {
			c.TLS.Enabled = true
			c.APIKeyFile = file
		}), ""},
		{"a missing hostPort is rejected", base(func(c *temporal.Config) { c.HostPort = "" }), "hostPort"},
		{"a missing namespace is rejected", base(func(c *temporal.Config) { c.Namespace = "" }), "namespace"},
		{"certFile without keyFile is rejected", base(func(c *temporal.Config) {
			c.TLS = temporal.TLSConfig{Enabled: true, CertFile: file}
		}), "tls.keyFile"},
		{"keyFile without certFile is rejected", base(func(c *temporal.Config) {
			c.TLS = temporal.TLSConfig{Enabled: true, KeyFile: file}
		}), "tls.certFile"},
		{"a tls file with tls disabled is rejected", base(func(c *temporal.Config) {
			c.TLS.CAFile = file
		}), "tls.caFile"},
		{"a serverName with tls disabled is rejected", base(func(c *temporal.Config) {
			c.TLS.ServerName = "x"
		}), "tls.serverName"},
		{"an apiKeyFile without tls is rejected", base(func(c *temporal.Config) {
			c.APIKeyFile = file
		}), "apiKeyFile"},
		{"an apiKeyFile with a cert pair is rejected", base(func(c *temporal.Config) {
			c.TLS = temporal.TLSConfig{Enabled: true, CertFile: file, KeyFile: file}
			c.APIKeyFile = file
		}), "apiKeyFile: cannot be combined with tls.certFile and tls.keyFile"},
		{"a missing caFile is rejected", base(func(c *temporal.Config) {
			c.TLS = temporal.TLSConfig{Enabled: true, CAFile: missing}
		}), "tls.caFile"},
		{"a missing certFile is rejected", base(func(c *temporal.Config) {
			c.TLS = temporal.TLSConfig{Enabled: true, CertFile: missing, KeyFile: file}
		}), "tls.certFile"},
		{"a missing apiKeyFile is rejected", base(func(c *temporal.Config) {
			c.TLS.Enabled = true
			c.APIKeyFile = missing
		}), "apiKeyFile"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := tt.cfg.Validate()
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}

			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}
