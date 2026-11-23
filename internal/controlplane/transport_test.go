package controlplane_test

import (
	"context"
	"crypto/tls"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/go-logr/logr/testr"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"

	"github.com/pseudomuto/tmprl-connector/controlplane/sites/v1"
	"github.com/pseudomuto/tmprl-connector/internal/controlplane"
	"github.com/pseudomuto/tmprl-connector/internal/identity/identitytest"
)

// Denylisting an account only affects new handshakes, so MaxConnectionAge is
// what forces an already-connected account to reconnect and get rejected. These
// tests use the same established connection before and after the denial.
func TestDeniedAccountLosesEstablishedConnection(t *testing.T) {
	t.Parallel()

	const reload, tick = 20 * time.Millisecond, 20 * time.Millisecond

	t.Run("connections are cut off once they age out", func(t *testing.T) {
		t.Parallel()

		aging := func(cfg controlplane.Config) (*controlplane.Server, error) {
			return controlplane.NewServerWithConnectionAge(cfg, 300*time.Millisecond, 100*time.Millisecond)
		}

		register, deny := startDenyableServer(t, aging, reload)
		require.NoError(t, register(), "account should be accepted before it's denied")

		deny()
		require.Eventually(t, func() bool { return register() != nil }, 5*time.Second, tick)
	})

	t.Run("without aging, the established connection outlives the denial", func(t *testing.T) {
		t.Parallel()

		register, deny := startDenyableServer(t, controlplane.NewServer, reload)
		require.NoError(t, register())

		deny()
		require.Never(t, func() bool { return register() != nil }, time.Second, tick)
	})
}

// startDenyableServer runs a server built by newServer with one account client
// connection. It returns a function making a Register call on that single
// connection, and one that denies the account's intermediate.
func startDenyableServer(
	t *testing.T,
	newServer func(controlplane.Config) (*controlplane.Server, error),
	reload time.Duration,
) (register func() error, deny func()) {
	t.Helper()
	dir := t.TempDir()

	root := identitytest.NewRoot(t, "root")
	account := root.NewIntermediate(t, "acme intermediate", identitytest.AccountURI("acmeco"))

	rootsFile := filepath.Join(dir, "roots.pem")
	denyFile := filepath.Join(dir, "denied.txt")
	identitytest.WriteCAs(t, rootsFile, root)
	require.NoError(t, os.WriteFile(denyFile, nil, 0o600))
	certFile, keyFile := identitytest.WriteKeyPair(t, dir, "server", root.IssueServer(t))

	srv, err := newServer(controlplane.Config{
		CertFile:                certFile,
		KeyFile:                 keyFile,
		ClientCAFile:            rootsFile,
		DeniedIntermediatesFile: denyFile,
		TrustReloadInterval:     reload,
		Logger:                  testr.New(t),
		ShutdownTimeout:         time.Second,
	})
	require.NoError(t, err)

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx, lis) }()

	leaf := account.IssueClient(t, "acme service")
	conn, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{
		MinVersion:   tls.VersionTLS13,
		RootCAs:      identitytest.Pool(root),
		Certificates: []tls.Certificate{leaf},
	})))
	require.NoError(t, err)

	t.Cleanup(func() {
		_ = conn.Close()
		cancel()
		require.NoError(t, <-done)
	})

	client := sites.NewSitesServiceClient(conn)
	register = func() error {
		_, err := client.Register(t.Context(), &sites.RegisterRequest{Id: "gcp-us-east1-001"})
		return err
	}
	deny = func() {
		require.NoError(t, os.WriteFile(denyFile, []byte(identitytest.Fingerprint(account.Cert)+"\n"), 0o600))
	}
	return register, deny
}
