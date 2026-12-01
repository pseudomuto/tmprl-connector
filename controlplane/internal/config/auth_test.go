package config_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/config"
)

func TestAuthValidate(t *testing.T) {
	t.Parallel()

	pemFile := filepath.Join(t.TempDir(), "x.pem")
	require.NoError(t, os.WriteFile(pemFile, []byte("x"), 0o600))

	valid := func() config.Auth {
		return config.Auth{
			Listener:    config.Listener{Addr: ":8444"},
			PublicURL:   "https://cp.example.com",
			GRPCAddress: "cp.example.com:443",
		}
	}

	tests := []struct {
		name    string
		change  func(*config.Auth)
		wantErr string // empty when valid
	}{
		{
			name:   "a complete block is valid",
			change: func(*config.Auth) {},
		},
		{
			name:   "a public URL with a port is valid",
			change: func(a *config.Auth) { a.PublicURL = "https://cp.example.com:8444" },
		},
		{
			name: "a key and cert together are valid",
			change: func(a *config.Auth) {
				a.Listener.KeyFile, a.Listener.CertFile = pemFile, pemFile
			},
		},
		{
			name:    "a cert without a key is invalid",
			change:  func(a *config.Auth) { a.Listener.CertFile = pemFile },
			wantErr: "key: is required",
		},
		{
			name:    "a key without a cert is invalid",
			change:  func(a *config.Auth) { a.Listener.KeyFile = pemFile },
			wantErr: "cert: is required",
		},
		{
			name:    "a missing addr is invalid",
			change:  func(a *config.Auth) { a.Listener.Addr = "" },
			wantErr: "addr: is not a valid host:port",
		},
		{
			name:    "a missing public URL is invalid",
			change:  func(a *config.Auth) { a.PublicURL = "" },
			wantErr: "publicUrl: is required",
		},
		{
			name:    "an http public URL is invalid",
			change:  func(a *config.Auth) { a.PublicURL = "http://cp.example.com" },
			wantErr: `publicUrl: "http://cp.example.com" must be an https URL`,
		},
		{
			name:    "a public URL without a host is invalid",
			change:  func(a *config.Auth) { a.PublicURL = "https:///x" },
			wantErr: `publicUrl: "https:///x" must be an https URL`,
		},
		{
			name:    "a public URL with a path is invalid",
			change:  func(a *config.Auth) { a.PublicURL = "https://cp.example.com/x" },
			wantErr: `publicUrl: "https://cp.example.com/x" must have no path`,
		},
		{
			name:    "a public URL with a trailing slash is invalid",
			change:  func(a *config.Auth) { a.PublicURL = "https://cp.example.com/" },
			wantErr: `publicUrl: "https://cp.example.com/" must have no path`,
		},
		{
			name:    "a public URL with a query is invalid",
			change:  func(a *config.Auth) { a.PublicURL = "https://cp.example.com?a=b" },
			wantErr: `publicUrl: "https://cp.example.com?a=b" must have no query, fragment, or user info`,
		},
		{
			name:    "a public URL with a fragment is invalid",
			change:  func(a *config.Auth) { a.PublicURL = "https://cp.example.com#f" },
			wantErr: `publicUrl: "https://cp.example.com#f" must have no query, fragment, or user info`,
		},
		{
			name:    "a public URL with user info is invalid",
			change:  func(a *config.Auth) { a.PublicURL = "https://u:p@cp.example.com" },
			wantErr: `publicUrl: "https://u:p@cp.example.com" must have no query, fragment, or user info`,
		},
		{
			name:    "a missing grpcAddress is invalid",
			change:  func(a *config.Auth) { a.GRPCAddress = "" },
			wantErr: "grpcAddress: is required",
		},
		{
			name:    "a grpcAddress without a port is invalid",
			change:  func(a *config.Auth) { a.GRPCAddress = "cp.example.com" },
			wantErr: "grpcAddress: is not a valid host:port",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			a := valid()
			tt.change(&a)
			err := a.Validate()

			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.EqualError(t, err, tt.wantErr)
		})
	}
}
