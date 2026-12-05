package sitedetails_test

import (
	"maps"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/tasks/internal/sitedetails"
)

func TestConfigFromEnv(t *testing.T) {
	t.Parallel()

	write := func(t *testing.T, files map[string]string) string {
		t.Helper()
		dir := t.TempDir()
		for name, body := range files {
			require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600))
		}
		return dir
	}

	tests := []struct {
		name    string
		env     map[string]string
		files   map[string]string
		want    func(dir string) sitedetails.Config
		wantErr string
	}{
		{
			name:    "a missing host port is an error",
			env:     map[string]string{"TMPRL_TEMPORAL_TLS": "false"},
			wantErr: "TMPRL_TEMPORAL_HOST_PORT",
		},
		{
			name: "a token without TLS is an error",
			env: map[string]string{
				"TMPRL_TEMPORAL_HOST_PORT": "t:7233",
				"TMPRL_TEMPORAL_TLS":       "false",
			},
			files:   map[string]string{"token": "secret"},
			wantErr: "TLS",
		},
		{
			name: "a prometheus token with an http URL is an error",
			env: map[string]string{
				"TMPRL_TEMPORAL_HOST_PORT": "t:7233",
				"TMPRL_TEMPORAL_TLS":       "true",
				"TMPRL_PROMETHEUS_URL":     "http://prom:9090",
			},
			files:   map[string]string{"prometheus-token": "secret"},
			wantErr: "https",
		},
		{
			name: "an empty token file is an error",
			env: map[string]string{
				"TMPRL_TEMPORAL_HOST_PORT": "t:7233",
				"TMPRL_TEMPORAL_TLS":       "true",
			},
			files:   map[string]string{"token": "\n"},
			wantErr: "token is empty",
		},
		{
			name: "an empty prometheus token file is an error",
			env: map[string]string{
				"TMPRL_TEMPORAL_HOST_PORT": "t:7233",
				"TMPRL_TEMPORAL_TLS":       "true",
				"TMPRL_PROMETHEUS_URL":     "https://prom:9090",
			},
			files:   map[string]string{"prometheus-token": ""},
			wantErr: "prometheus-token is empty",
		},
		{
			name: "TLS other than true or false is an error",
			env: map[string]string{
				"TMPRL_TEMPORAL_HOST_PORT": "t:7233",
				"TMPRL_TEMPORAL_TLS":       "yes",
			},
			wantErr: "TMPRL_TEMPORAL_TLS",
		},
		{
			name: "TLS is read from the env as true",
			env: map[string]string{
				"TMPRL_TEMPORAL_HOST_PORT": "t:7233",
				"TMPRL_TEMPORAL_TLS":       "true",
			},
			want: func(string) sitedetails.Config {
				return sitedetails.Config{HostPort: "t:7233", TLS: true, Window: time.Hour}
			},
		},
		{
			name: "TLS is read from the env as false",
			env: map[string]string{
				"TMPRL_TEMPORAL_HOST_PORT": "t:7233",
				"TMPRL_TEMPORAL_TLS":       "false",
			},
			want: func(string) sitedetails.Config {
				return sitedetails.Config{HostPort: "t:7233", Window: time.Hour}
			},
		},
		{
			name: "settings are read from the env",
			env: map[string]string{
				"TMPRL_TEMPORAL_HOST_PORT":   "t:7233",
				"TMPRL_TEMPORAL_SERVER_NAME": "frontend.example",
				"TMPRL_TEMPORAL_TLS":         "true",
				"TMPRL_PROMETHEUS_URL":       "https://prom:9090",
				"TMPRL_PROMETHEUS_SELECTOR":  `{job="temporal"}`,
			},
			files: map[string]string{"token": "a", "prometheus-token": "b"},
			want: func(dir string) sitedetails.Config {
				return sitedetails.Config{
					HostPort:           "t:7233",
					ServerName:         "frontend.example",
					TLS:                true,
					CredentialsDir:     dir,
					PrometheusURL:      "https://prom:9090",
					PrometheusSelector: `{job="temporal"}`,
					Window:             time.Hour,
				}
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := ""
			if tc.files != nil {
				dir = write(t, tc.files)
			}
			env := map[string]string{}
			maps.Copy(env, tc.env)
			if dir != "" {
				env["TMPRL_TEMPORAL_CREDENTIALS_DIR"] = dir
			}

			got, err := sitedetails.ConfigFromEnv(func(k string) string { return env[k] }, time.Hour)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.want(dir), got)
		})
	}
}

func TestConfigFromEnvUnreadableCredentials(t *testing.T) {
	t.Parallel()

	// A file where the directory should be makes every stat fail with
	// something other than "not found".
	f := filepath.Join(t.TempDir(), "file")
	require.NoError(t, os.WriteFile(f, nil, 0o600))
	env := map[string]string{
		"TMPRL_TEMPORAL_HOST_PORT":       "t:7233",
		"TMPRL_TEMPORAL_TLS":             "true",
		"TMPRL_TEMPORAL_CREDENTIALS_DIR": f,
	}

	_, err := sitedetails.ConfigFromEnv(func(k string) string { return env[k] }, time.Hour)
	require.ErrorContains(t, err, "token")
}
