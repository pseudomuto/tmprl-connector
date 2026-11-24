package controlplane_test

import (
	"context"
	"crypto/tls"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"buf.build/gen/go/bufbuild/protovalidate/protocolbuffers/go/buf/validate"
	"github.com/go-logr/logr/testr"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	reflectionpb "google.golang.org/grpc/reflection/grpc_reflection_v1"
	"google.golang.org/grpc/status"

	"github.com/pseudomuto/tmprl-connector/controlplane/accounts/v1"
	"github.com/pseudomuto/tmprl-connector/dataplane/sites/v1"
	"github.com/pseudomuto/tmprl-connector/internal/controlplane"
	"github.com/pseudomuto/tmprl-connector/internal/identity/identitytest"
)

// testEnv is a root CA, a server certificate it issued, and one account
// issuing CA, with the server's files written to disk. Its account client is
// the "acme" service account in "acmeco".
type testEnv struct {
	Root    *identitytest.CA
	Issuing *identitytest.CA

	RootFile       string
	ServerCertFile string
	ServerKeyFile  string
}

func TestServerServesRegisterOverMTLS(t *testing.T) {
	t.Parallel()

	env := newTestEnv(t)
	addr := startServer(t, env.Config(t))
	conn := dial(t, addr, env.ClientTLS(env.AccountClient(t)))

	resp, err := sites.NewSitesServiceClient(conn).Register(t.Context(), &sites.RegisterRequest{Id: "gcp-us-east1-001"})

	require.NoError(t, err)
	require.NotNil(t, resp)
}

// The admin rules themselves are tested in identity; this checks the Server
// enforces them on AccountsService.
func TestServerRequiresGlobalAdminForAccounts(t *testing.T) {
	t.Parallel()

	env := newTestEnv(t)
	addr := startServer(t, env.Config(t))
	conn := dial(t, addr, env.ClientTLS(env.AccountClient(t)))

	_, err := accounts.NewAccountsServiceClient(conn).Create(t.Context(), &accounts.CreateRequest{Name: "Acme Corp"})

	require.Equal(t, codes.PermissionDenied, status.Code(err), "service accounts are never global admins; error: %v", err)
}

func TestServerRejectsClientWithoutCertificate(t *testing.T) {
	t.Parallel()

	env := newTestEnv(t)
	addr := startServer(t, env.Config(t))
	conn := dial(t, addr, env.ClientTLS(nil))

	_, err := sites.NewSitesServiceClient(conn).Register(t.Context(), &sites.RegisterRequest{Id: "gcp-us-east1-001"})

	require.Error(t, err)
	require.Equal(t, codes.Unavailable, status.Code(err), "error: %v", err)
}

func TestServerValidatesRequests(t *testing.T) {
	t.Parallel()

	env := newTestEnv(t)
	addr := startServer(t, env.Config(t))
	conn := dial(t, addr, env.ClientTLS(env.AccountClient(t)))

	resp, err := sites.NewSitesServiceClient(conn).Register(t.Context(), &sites.RegisterRequest{Id: "Not_A_Valid_Name"})
	require.Nil(t, resp)

	st, ok := status.FromError(err)
	require.True(t, ok, "expected a gRPC status error, got: %v", err)
	require.Equal(t, codes.InvalidArgument, st.Code(), "error: %v", err)

	var violations *validate.Violations
	for _, d := range st.Details() {
		if v, ok := d.(*validate.Violations); ok {
			violations = v
		}
	}
	require.NotNil(t, violations, "missing buf.validate.Violations detail; details: %v", st.Details())
	require.NotEmpty(t, violations.GetViolations())
	require.Equal(t, "id", violations.GetViolations()[0].GetField().GetElements()[0].GetFieldName())
}

func TestServerReportsHealthy(t *testing.T) {
	t.Parallel()

	env := newTestEnv(t)
	addr := startServer(t, env.Config(t))
	conn := dial(t, addr, env.ClientTLS(env.AccountClient(t)))

	resp, err := healthpb.NewHealthClient(conn).Check(t.Context(), &healthpb.HealthCheckRequest{})

	require.NoError(t, err)
	require.Equal(t, healthpb.HealthCheckResponse_SERVING, resp.GetStatus())
}

func TestServerSupportsReflection(t *testing.T) {
	t.Parallel()

	env := newTestEnv(t)
	addr := startServer(t, env.Config(t))
	conn := dial(t, addr, env.ClientTLS(env.AccountClient(t)))

	stream, err := reflectionpb.NewServerReflectionClient(conn).ServerReflectionInfo(t.Context())
	require.NoError(t, err)
	require.NoError(t, stream.Send(&reflectionpb.ServerReflectionRequest{
		MessageRequest: &reflectionpb.ServerReflectionRequest_ListServices{},
	}))

	resp, err := stream.Recv()
	require.NoError(t, err)

	var names []string
	for _, svc := range resp.GetListServicesResponse().GetService() {
		names = append(names, svc.GetName())
	}
	require.Contains(t, names, "sites.v1.SitesService")
}

func TestNewServerRejectsBadTLSConfig(t *testing.T) {
	t.Parallel()

	env := newTestEnv(t)

	notPEM := filepath.Join(t.TempDir(), "not-a-ca.pem")
	require.NoError(t, os.WriteFile(notPEM, []byte("definitely not PEM"), 0o600))

	tests := []struct {
		name    string
		cfg     controlplane.Config
		wantErr string
	}{
		{
			name:    "no TLS files",
			cfg:     controlplane.Config{},
			wantErr: "ClientCAFile is required",
		},
		{
			name:    "no server certificate files",
			cfg:     controlplane.Config{ClientCAFile: env.RootFile},
			wantErr: "CertFile and KeyFile are required",
		},
		{
			name: "missing client CA",
			cfg: controlplane.Config{
				CertFile: env.ServerCertFile,
				KeyFile:  env.ServerKeyFile,
			},
			wantErr: "ClientCAFile is required",
		},
		{
			name: "server cert file doesn't exist",
			cfg: controlplane.Config{
				CertFile:     filepath.Join(t.TempDir(), "missing.pem"),
				KeyFile:      env.ServerKeyFile,
				ClientCAFile: env.RootFile,
			},
			wantErr: "loading server certificate",
		},
		{
			name: "client CA file has no certificates",
			cfg: controlplane.Config{
				CertFile:     env.ServerCertFile,
				KeyFile:      env.ServerKeyFile,
				ClientCAFile: notPEM,
			},
			wantErr: "no PEM certificates found",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			tt.cfg.Logger = testr.New(t)

			srv, err := controlplane.NewServer(tt.cfg)

			require.Nil(t, srv)
			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}

// The trust rules themselves are tested in the identity package. These tests
// only check that the server wires them into the TLS handshake.

func TestServerRejectsDeniedServiceAccount(t *testing.T) {
	t.Parallel()

	env := newTestEnv(t)
	otherLeaf := env.Issuing.IssueServiceAccount(t, "acmeco", "other")

	cfg := env.Config(t)
	cfg.DenylistFile = filepath.Join(t.TempDir(), "denied.txt")
	require.NoError(t, os.WriteFile(cfg.DenylistFile, []byte("service-account acmeco/acme\n"), 0o600))
	addr := startServer(t, cfg)

	requireRejected(t, dial(t, addr, env.ClientTLS(env.AccountClient(t))))
	requireAccepted(t, dial(t, addr, env.ClientTLS(&otherLeaf)))
}

// Reloading the denylist on a live server is covered by
// TestDeniedAccountLosesEstablishedConnection.
func TestServerAcceptsClientsUnderRotatedRoot(t *testing.T) {
	t.Parallel()

	env := newTestEnv(t)

	cfg := env.Config(t)
	cfg.TrustReloadInterval = 20 * time.Millisecond
	addr := startServer(t, cfg)

	newRoot := identitytest.NewRoot(t, "new root")
	newIssuing := newRoot.NewIssuingCA(t, "new issuing")
	newLeaf := newIssuing.IssueServiceAccount(t, "initech", "initech")
	// The client must trust whichever root signed the server cert, which is
	// still the old one.
	newClient := &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: identitytest.Pool(env.Root), Certificates: []tls.Certificate{newLeaf}}

	// A new connection (and so a new handshake) per attempt, since reloads only
	// affect new connections.
	succeeds := func() bool {
		_, err := sites.NewSitesServiceClient(dial(t, addr, newClient)).
			Register(t.Context(), &sites.RegisterRequest{Id: "gcp-us-east1-001"})
		return err == nil
	}

	require.False(t, succeeds(), "client under an unknown root should be rejected before the reload")
	identitytest.WriteCAs(t, env.RootFile, env.Root, newRoot)
	require.Eventually(t, succeeds, 2*time.Second, 20*time.Millisecond)
}

// Config returns a server config using the env's certificates.
func (e *testEnv) Config(t *testing.T) controlplane.Config {
	return controlplane.Config{
		CertFile:        e.ServerCertFile,
		KeyFile:         e.ServerKeyFile,
		ClientCAFile:    e.RootFile,
		Logger:          testr.New(t),
		ShutdownTimeout: 5 * time.Second,
	}
}

// AccountClient issues a client certificate for the "acme" service account
// in "acmeco" from the env's issuing CA.
func (e *testEnv) AccountClient(t *testing.T) *tls.Certificate {
	cert := e.Issuing.IssueServiceAccount(t, "acmeco", "acme")
	return &cert
}

// ClientTLS returns a client TLS config that trusts the env's root and presents
// cert, or no certificate when nil.
func (e *testEnv) ClientTLS(cert *tls.Certificate) *tls.Config {
	cfg := &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: identitytest.Pool(e.Root)}
	if cert != nil {
		cfg.Certificates = []tls.Certificate{*cert}
	}
	return cfg
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()

	dir := t.TempDir()
	root := identitytest.NewRoot(t, "test root")
	env := &testEnv{
		Root:     root,
		Issuing:  root.NewIssuingCA(t, "issuing"),
		RootFile: filepath.Join(dir, "roots.pem"),
	}

	identitytest.WriteCAs(t, env.RootFile, root)
	env.ServerCertFile, env.ServerKeyFile = identitytest.WriteKeyPair(t, dir, "server", root.IssueServer(t))

	return env
}

// requireRejected asserts that an RPC on conn fails at the TLS handshake.
func requireRejected(t *testing.T, conn *grpc.ClientConn) {
	t.Helper()

	_, err := sites.NewSitesServiceClient(conn).Register(t.Context(), &sites.RegisterRequest{Id: "gcp-us-east1-001"})
	require.Error(t, err)
	require.Equal(t, codes.Unavailable, status.Code(err), "error: %v", err)
}

// requireAccepted asserts that an RPC on conn succeeds.
func requireAccepted(t *testing.T, conn *grpc.ClientConn) {
	t.Helper()

	_, err := sites.NewSitesServiceClient(conn).Register(t.Context(), &sites.RegisterRequest{Id: "gcp-us-east1-001"})
	require.NoError(t, err)
}

// startServer runs a Server on a random localhost port for the duration of the
// test and returns its address. Cleanup cancels it and requires a clean
// shutdown.
func startServer(t *testing.T, cfg controlplane.Config) string {
	t.Helper()

	srv, err := controlplane.NewServer(cfg)
	require.NoError(t, err)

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

func dial(t *testing.T, addr string, tlsCfg *tls.Config) *grpc.ClientConn {
	t.Helper()

	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(credentials.NewTLS(tlsCfg)))
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })

	return conn
}
