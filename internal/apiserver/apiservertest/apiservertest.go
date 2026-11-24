// Package apiservertest has helpers for testing API servers built on
// apiserver: a throwaway PKI with its files on disk, and running a server
// and dialing it for the duration of a test.
package apiservertest

import (
	"context"
	"crypto/tls"
	"net"
	"path/filepath"
	"testing"

	"github.com/go-logr/logr"
	"github.com/go-logr/logr/testr"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"

	"github.com/pseudomuto/tmprl-connector/internal/apiserver"
	"github.com/pseudomuto/tmprl-connector/internal/identity/identitytest"
)

// Env is a root CA, a server certificate it issued, and an issuing CA for
// service accounts, with the server's files written to disk. Its account
// client is the "acme" service account in "acmeco".
type Env struct {
	Root    *identitytest.CA
	Issuing *identitytest.CA

	RootFile       string
	ServerCertFile string
	ServerKeyFile  string
}

// NewEnv creates an Env in a temp dir removed when the test ends.
func NewEnv(t testing.TB) *Env {
	t.Helper()

	dir := t.TempDir()
	root := identitytest.NewRoot(t, "test root")
	env := &Env{
		Root:     root,
		Issuing:  root.NewIssuingCA(t, "issuing"),
		RootFile: filepath.Join(dir, "roots.pem"),
	}

	identitytest.WriteCAs(t, env.RootFile, root)
	env.ServerCertFile, env.ServerKeyFile = identitytest.WriteKeyPair(t, dir, "server", root.IssueServer(t))

	return env
}

// Start runs srv on a random localhost port for the duration of the test and
// returns its address. Cleanup cancels it and requires a clean shutdown.
func Start(t testing.TB, srv *apiserver.Server) string {
	t.Helper()

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx, lis) }()

	t.Cleanup(func() {
		cancel()
		require.NoError(t, <-done, "Serve should return nil after a context-triggered shutdown")
	})

	return lis.Addr().String()
}

// Dial returns a client connection to addr, closed when the test ends.
func Dial(t testing.TB, addr string, tlsCfg *tls.Config) *grpc.ClientConn {
	t.Helper()

	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(credentials.NewTLS(tlsCfg)))
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })

	return conn
}

// Config returns a server config using the env's server certificate.
func (e *Env) Config(t testing.TB) apiserver.Config {
	t.Helper()

	return apiserver.Config{
		CertFile: e.ServerCertFile,
		KeyFile:  e.ServerKeyFile,
		Logger:   testLogger(t),
	}
}

// AccountClient issues a client certificate for the "acme" service account
// in "acmeco" from the env's issuing CA.
func (e *Env) AccountClient(t testing.TB) *tls.Certificate {
	t.Helper()

	cert := e.Issuing.IssueServiceAccount(t, "acmeco", "acme")
	return &cert
}

// ClientTLS returns a client TLS config that trusts the env's root and presents
// cert, or no certificate when nil.
func (e *Env) ClientTLS(cert *tls.Certificate) *tls.Config {
	cfg := &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: identitytest.Pool(e.Root)}
	if cert != nil {
		cfg.Certificates = []tls.Certificate{*cert}
	}
	return cfg
}

// IssuingCAFiles writes the env's issuing CA certificate and key to a temp dir
// and returns their paths, for servers that sign service account
// certificates.
func (e *Env) IssuingCAFiles(t testing.TB) (certFile, keyFile string) {
	t.Helper()

	return identitytest.WriteKeyPair(t, t.TempDir(), "issuing-ca", e.Issuing.TLSCertificate())
}

func testLogger(t testing.TB) logr.Logger {
	return testr.NewWithInterface(t, testr.Options{})
}
