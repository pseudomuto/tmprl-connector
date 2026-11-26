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
		{
			name: "private hosts may be hostnames or IP literals",
			o:    config.OIDC{AllowedPrivateHosts: []string{"devoidc.tmprl-system.svc", "idp", "10.0.0.5", "::1"}},
		},
		{
			name:    "an empty private host is invalid",
			o:       config.OIDC{AllowedPrivateHosts: []string{"idp", " "}},
			wantErr: `allowedPrivateHosts[1]: " " is not a hostname`,
		},
		{
			name:    "a private host can't have a scheme",
			o:       config.OIDC{AllowedPrivateHosts: []string{"https://idp"}},
			wantErr: `allowedPrivateHosts[0]: "https://idp" is not a hostname`,
		},
		{
			name:    "a private host can't have a port",
			o:       config.OIDC{AllowedPrivateHosts: []string{"idp:8443"}},
			wantErr: `allowedPrivateHosts[0]: "idp:8443" is not a hostname`,
		},
		{
			name:    "a private host can't have a path",
			o:       config.OIDC{AllowedPrivateHosts: []string{"idp/platform"}},
			wantErr: `allowedPrivateHosts[0]: "idp/platform" is not a hostname`,
		},
		{
			name: "shared issuers may be https issuer URLs",
			o:    config.OIDC{SharedIssuers: []string{"https://accounts.google.com", "https://idp.example.com/tenant"}},
		},
		{
			name:    "a plain HTTP shared issuer is invalid",
			o:       config.OIDC{SharedIssuers: []string{"https://accounts.google.com", "http://idp.example.com"}},
			wantErr: `sharedIssuers[1]: issuer "http://idp.example.com" must be an https URL without user info, query, or fragment`,
		},
		{
			name:    "an empty shared issuer is invalid",
			o:       config.OIDC{SharedIssuers: []string{""}},
			wantErr: `sharedIssuers[0]: issuer "" must be an https URL without user info, query, or fragment`,
		},
		{
			name: "a shared issuer can't be listed twice",
			o: config.OIDC{SharedIssuers: []string{
				"https://accounts.google.com", "https://idp.example.com", "https://accounts.google.com",
			}},
			wantErr: "sharedIssuers: contains duplicate value: https://accounts.google.com",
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
