package config_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/pseudomuto/go/slices"
	"github.com/pseudomuto/go/validate"
	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/config"
)

func TestListenerValidate(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	keyFile := filepath.Join(dir, "tls.key")
	certFile := filepath.Join(dir, "tls.crt")
	for _, f := range []string{keyFile, certFile} {
		require.NoError(t, os.WriteFile(f, []byte("pem"), 0o600))
	}
	missing := filepath.Join(dir, "missing.pem")

	tests := []struct {
		name    string
		l       config.Listener
		wantErr string // empty when the listener is valid
	}{
		{name: "a port alone is valid", l: config.Listener{Addr: ":8443"}},
		{name: "a host and port are valid", l: config.Listener{Addr: "localhost:8443"}},
		{name: "an IPv6 host is valid", l: config.Listener{Addr: "[::1]:8443"}},
		{name: "port 0 is valid", l: config.Listener{Addr: ":0"}},
		{
			name: "existing key and cert files are valid",
			l:    config.Listener{Addr: ":8443", KeyFile: keyFile, CertFile: certFile},
		},
		{name: "an address is required", l: config.Listener{}, wantErr: "addr: is not a valid host:port"},
		{name: "a port is required", l: config.Listener{Addr: "localhost"}, wantErr: "addr: is not a valid host:port"},
		{name: "a named port is invalid", l: config.Listener{Addr: ":https"}, wantErr: "addr: is not a valid host:port"},
		{name: "a port over 65535 is invalid", l: config.Listener{Addr: ":65536"}, wantErr: "addr: is not a valid host:port"},
		{name: "a path is not a host", l: config.Listener{Addr: "a/b:8443"}, wantErr: "addr: is not a valid host:port"},
		{
			name:    "a missing key file is invalid",
			l:       config.Listener{Addr: ":8443", KeyFile: missing},
			wantErr: "key: file not found: " + missing,
		},
		{
			name:    "a missing cert file is invalid",
			l:       config.Listener{Addr: ":8443", CertFile: missing},
			wantErr: "cert: file not found: " + missing,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := tt.l.Validate()
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}

			require.EqualError(t, err, tt.wantErr)
		})
	}
}

func TestListenerValidateReportsEveryProblem(t *testing.T) {
	t.Parallel()

	missing := filepath.Join(t.TempDir(), "missing.pem")
	err := (&config.Listener{Addr: "nope", KeyFile: missing, CertFile: missing}).Validate()

	var verrs validate.Errors
	require.True(t, errors.As(err, &verrs), "err: %v", err)

	fields := slices.Map(verrs, validate.Error.Field)
	require.Equal(t, []string{"addr", "key", "cert"}, fields)
}
