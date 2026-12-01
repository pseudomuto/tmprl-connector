package config_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/config"
)

func TestDexValidate(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	file := func(name string) string {
		path := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(path, []byte("x"), 0o600))
		return path
	}
	caFile, certFile, keyFile := file("ca.pem"), file("tls.crt"), file("tls.key")
	missing := filepath.Join(dir, "missing")

	valid := func() config.Dex {
		return config.Dex{
			Issuer:            "https://dex.example.com",
			WebURL:            "https://dex.tmprl-system.svc:5554/auth",
			GRPCAddr:          "dex.tmprl-system.svc:5557",
			CAFile:            caFile,
			CertFile:          certFile,
			KeyFile:           keyFile,
			IgnoredConnectors: []string{"local", "ops"},
		}
	}

	tests := []struct {
		name    string
		change  func(*config.Dex)
		wantErr string // empty when valid
	}{
		{
			name:   "a complete block is valid",
			change: func(*config.Dex) {},
		},
		{
			name:   "no ignored connectors is valid",
			change: func(d *config.Dex) { d.IgnoredConnectors = nil },
		},
		{
			name:    "a missing issuer is invalid",
			change:  func(d *config.Dex) { d.Issuer = "" },
			wantErr: `issuer: issuer "" must be an https URL without user info, query, or fragment`,
		},
		{
			name:    "an http issuer is invalid",
			change:  func(d *config.Dex) { d.Issuer = "http://dex.example.com" },
			wantErr: `issuer: issuer "http://dex.example.com" must be an https URL without user info, query, or fragment`,
		},
		{
			name:    "a missing webUrl is invalid",
			change:  func(d *config.Dex) { d.WebURL = "" },
			wantErr: "webUrl: is required",
		},
		{
			name:    "an http webUrl is invalid",
			change:  func(d *config.Dex) { d.WebURL = "http://dex.tmprl-system.svc:5556/auth" },
			wantErr: `webUrl: "http://dex.tmprl-system.svc:5556/auth" must be an https URL with the path /auth`,
		},
		{
			name:    "a webUrl with the path / is invalid",
			change:  func(d *config.Dex) { d.WebURL = "https://dex.tmprl-system.svc:5554/" },
			wantErr: `webUrl: "https://dex.tmprl-system.svc:5554/" must be an https URL with the path /auth`,
		},
		{
			name:    "a missing grpcAddr is invalid",
			change:  func(d *config.Dex) { d.GRPCAddr = "" },
			wantErr: "grpcAddr: is required",
		},
		{
			name:    "a grpcAddr without a port is invalid",
			change:  func(d *config.Dex) { d.GRPCAddr = "dex.tmprl-system.svc" },
			wantErr: "grpcAddr: is not a valid host:port",
		},
		{
			name:    "a grpcAddr without a host is invalid",
			change:  func(d *config.Dex) { d.GRPCAddr = ":5557" },
			wantErr: "grpcAddr: is not a valid host:port",
		},
		{
			name:    "an unset caFile is invalid",
			change:  func(d *config.Dex) { d.CAFile = "" },
			wantErr: "caFile: is required",
		},
		{
			name:    "an unset certFile is invalid",
			change:  func(d *config.Dex) { d.CertFile = "" },
			wantErr: "certFile: is required",
		},
		{
			name:    "an unset keyFile is invalid",
			change:  func(d *config.Dex) { d.KeyFile = "" },
			wantErr: "keyFile: is required",
		},
		{
			name:    "a missing caFile is invalid",
			change:  func(d *config.Dex) { d.CAFile = missing },
			wantErr: "caFile: file not found: " + missing,
		},
		{
			name:    "a missing certFile is invalid",
			change:  func(d *config.Dex) { d.CertFile = missing },
			wantErr: "certFile: file not found: " + missing,
		},
		{
			name:    "a missing keyFile is invalid",
			change:  func(d *config.Dex) { d.KeyFile = missing },
			wantErr: "keyFile: file not found: " + missing,
		},
		{
			name:    "a connector can't be ignored twice",
			change:  func(d *config.Dex) { d.IgnoredConnectors = []string{"local", "ops", "local"} },
			wantErr: "ignoredConnectors: contains duplicate value: local",
		},
		{
			name:    "an account's connector can't be ignored",
			change:  func(d *config.Dex) { d.IgnoredConnectors = []string{"local", "acme1.okta"} },
			wantErr: `ignoredConnectors[1]: "acme1.okta" is an account connector ID, which the control plane manages`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			d := valid()
			tt.change(&d)
			err := d.Validate()

			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.EqualError(t, err, tt.wantErr)
		})
	}
}
