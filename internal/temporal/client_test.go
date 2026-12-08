package temporal_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/require"
	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/sdk/client"

	"github.com/pseudomuto/tmprl-connector/internal/identity/identitytest"
	"github.com/pseudomuto/tmprl-connector/internal/temporal"
)

func TestClientOptions(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	root := identitytest.NewRoot(t, "root")
	caFile := filepath.Join(dir, "ca.pem")
	identitytest.WriteCAs(t, caFile, root)
	certFile, keyFile := identitytest.WriteKeyPair(t, dir, "client", root.IssueClient(t, "worker"))

	writeKey := func(contents string) string {
		path := filepath.Join(t.TempDir(), "key")
		require.NoError(t, os.WriteFile(path, []byte(contents), 0o600))

		return path
	}

	base := temporal.Config{HostPort: "temporal:7233", Namespace: "default"}

	t.Run("plaintext has no TLS and no credentials", func(t *testing.T) {
		t.Parallel()

		opts, err := temporal.ClientOptions(base, logr.Discard())
		require.NoError(t, err)
		require.Equal(t, "temporal:7233", opts.HostPort)
		require.Equal(t, "default", opts.Namespace)
		require.Nil(t, opts.ConnectionOptions.TLS)
		require.Nil(t, opts.Credentials)
	})

	t.Run("TLS with no CA uses the system roots", func(t *testing.T) {
		t.Parallel()

		cfg := base
		cfg.TLS = temporal.TLSConfig{Enabled: true, ServerName: "temporal.example"}

		opts, err := temporal.ClientOptions(cfg, logr.Discard())
		require.NoError(t, err)
		require.NotNil(t, opts.ConnectionOptions.TLS)
		require.Nil(t, opts.ConnectionOptions.TLS.RootCAs)
		require.Equal(t, "temporal.example", opts.ConnectionOptions.TLS.ServerName)
		require.Nil(t, opts.Credentials)
	})

	t.Run("a CA file sets the root CAs", func(t *testing.T) {
		t.Parallel()

		cfg := base
		cfg.TLS = temporal.TLSConfig{Enabled: true, CAFile: caFile}

		opts, err := temporal.ClientOptions(cfg, logr.Discard())
		require.NoError(t, err)
		require.NotNil(t, opts.ConnectionOptions.TLS.RootCAs)
	})

	t.Run("a CA file with no certificates is an error", func(t *testing.T) {
		t.Parallel()

		cfg := base
		cfg.TLS = temporal.TLSConfig{Enabled: true, CAFile: writeKey("not pem")}

		_, err := temporal.ClientOptions(cfg, logr.Discard())
		require.ErrorContains(t, err, "no PEM certificates")
	})

	t.Run("a cert and key set mTLS credentials", func(t *testing.T) {
		t.Parallel()

		cfg := base
		cfg.TLS = temporal.TLSConfig{Enabled: true, CertFile: certFile, KeyFile: keyFile}

		opts, err := temporal.ClientOptions(cfg, logr.Discard())
		require.NoError(t, err)
		require.NotNil(t, opts.Credentials)
	})

	t.Run("an unreadable key pair is an error", func(t *testing.T) {
		t.Parallel()

		cfg := base
		cfg.TLS = temporal.TLSConfig{Enabled: true, CertFile: caFile, KeyFile: keyFile}

		_, err := temporal.ClientOptions(cfg, logr.Discard())
		require.ErrorContains(t, err, "loading Temporal client certificate")
	})

	t.Run("an API key file sets credentials", func(t *testing.T) {
		t.Parallel()

		cfg := base
		cfg.TLS.Enabled = true
		cfg.APIKeyFile = writeKey("  secret-key\n")

		opts, err := temporal.ClientOptions(cfg, logr.Discard())
		require.NoError(t, err)
		require.NotNil(t, opts.Credentials)
	})

	t.Run("a cert pair without tls.enabled is an error", func(t *testing.T) {
		t.Parallel()

		cfg := base
		cfg.TLS = temporal.TLSConfig{CertFile: certFile, KeyFile: keyFile}

		_, err := temporal.ClientOptions(cfg, logr.Discard())
		require.ErrorContains(t, err, "requires tls.enabled")
	})

	t.Run("an API key without tls.enabled is an error", func(t *testing.T) {
		t.Parallel()

		cfg := base
		cfg.APIKeyFile = writeKey("secret")

		_, err := temporal.ClientOptions(cfg, logr.Discard())
		require.ErrorContains(t, err, "requires tls.enabled")
	})

	t.Run("an API key with a cert pair is an error", func(t *testing.T) {
		t.Parallel()

		cfg := base
		cfg.TLS = temporal.TLSConfig{Enabled: true, CertFile: certFile, KeyFile: keyFile}
		cfg.APIKeyFile = writeKey("secret")

		_, err := temporal.ClientOptions(cfg, logr.Discard())
		require.ErrorContains(t, err, "cannot be combined")
	})

	t.Run("an empty API key file is an error", func(t *testing.T) {
		t.Parallel()

		cfg := base
		cfg.TLS.Enabled = true
		cfg.APIKeyFile = writeKey(" \n")

		_, err := temporal.ClientOptions(cfg, logr.Discard())
		require.ErrorContains(t, err, "is empty")
	})
}

func TestNewClient(t *testing.T) {
	t.Parallel()

	t.Run("it doesn't connect until first use", func(t *testing.T) {
		t.Parallel()

		c, err := temporal.NewClient(temporal.Config{HostPort: "127.0.0.1:1", Namespace: "default"}, logr.Discard())
		require.NoError(t, err)
		c.Close()
	})

	t.Run("a bad config names the host port", func(t *testing.T) {
		t.Parallel()

		cfg := temporal.Config{HostPort: "temporal:7233", Namespace: "default", APIKeyFile: "/nonexistent"}
		_, err := temporal.NewClient(cfg, logr.Discard())
		require.ErrorContains(t, err, "creating Temporal client for temporal:7233")
	})
}

func TestStartOptions(t *testing.T) {
	t.Parallel()

	tests := map[string]string{
		"a task workflow's ID is passed through": "task/acme/123",
		"a site workflow's ID is passed through": "site/acme/edge-1",
	}

	for name, id := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			require.Equal(t, client.StartWorkflowOptions{
				ID:                       id,
				TaskQueue:                temporal.TaskQueue,
				WorkflowIDConflictPolicy: enumspb.WORKFLOW_ID_CONFLICT_POLICY_USE_EXISTING,
				WorkflowIDReusePolicy:    enumspb.WORKFLOW_ID_REUSE_POLICY_ALLOW_DUPLICATE,
			}, temporal.StartOptions(id))
		})
	}
}
