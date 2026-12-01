package dataplane_test

import (
	"context"
	"crypto/tls"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"

	"github.com/pseudomuto/tmprl-connector/dataplane/api/certificates/v1"
	statusv1 "github.com/pseudomuto/tmprl-connector/dataplane/api/status/v1"
	"github.com/pseudomuto/tmprl-connector/internal/identity"
	"github.com/pseudomuto/tmprl-connector/internal/identity/identitytest"
	"github.com/pseudomuto/tmprl-connector/internal/server"
	"github.com/pseudomuto/tmprl-connector/internal/server/servertest"
	"github.com/pseudomuto/tmprl-connector/operator/internal/dataplane"
)

type (
	// heartbeat is one call the fake status service saw.
	heartbeat struct {
		accountID, siteID, version string
		serial                     string
	}

	// fakeStatus records heartbeats with the caller's verified identity.
	fakeStatus struct {
		statusv1.UnimplementedStatusServiceServer

		mu    sync.Mutex
		calls []heartbeat

		// hang makes Heartbeat block until the call is canceled.
		hang bool
	}

	// fakeCertificates renews through the real signer, as the data plane does.
	fakeCertificates struct {
		certificates.UnimplementedCertificatesServiceServer

		signer *server.CertificateSigner
	}

	// testServer is a data plane stand-in with the real trust stack.
	testServer struct {
		addr   string
		env    *servertest.Env
		status *fakeStatus
	}
)

func TestClientHeartbeats(t *testing.T) {
	t.Parallel()

	srv := startServer(t, "")
	client := newClient(t, srv)
	creds := siteCredentials(t, srv.env, "acme", "1")

	require.NoError(t, client.Heartbeat(t.Context(), "acme", creds, "v1.2.3"))

	calls := srv.status.heartbeats()
	require.Len(t, calls, 1)
	require.Equal(t, "acmeco", calls[0].accountID)
	require.Equal(t, "acme", calls[0].siteID)
	require.Equal(t, "v1.2.3", calls[0].version)
}

func TestClientRenews(t *testing.T) {
	t.Parallel()

	srv := startServer(t, "")
	client := newClient(t, srv)
	creds := siteCredentials(t, srv.env, "acme", "1")

	renewed, err := client.Renew(t.Context(), "acme", creds)
	require.NoError(t, err)
	require.Equal(t, "acmeco", renewed.AccountID)
	require.Equal(t, "acme", renewed.SiteID)
	require.NotEqual(t, creds.KeyPEM, renewed.KeyPEM, "renewal uses a new key")
	require.NotEqual(t, creds.Certificate.Leaf.SerialNumber, renewed.Certificate.Leaf.SerialNumber)
	require.Empty(t, renewed.Version)

	require.NoError(t, client.Heartbeat(t.Context(), "acme", renewed, "v1"), "the renewed credentials work")
	calls := srv.status.heartbeats()
	require.Equal(t, renewed.Certificate.Leaf.SerialNumber.Text(16), calls[len(calls)-1].serial)
}

func TestClientReconnectsWhenCredentialsChange(t *testing.T) {
	t.Parallel()

	srv := startServer(t, "")
	client := newClient(t, srv)
	first := siteCredentials(t, srv.env, "acme", "1")
	second := siteCredentials(t, srv.env, "acme", "2")

	require.NoError(t, client.Heartbeat(t.Context(), "acme", first, "v1"))
	require.NoError(t, client.Heartbeat(t.Context(), "acme", second, "v1"))

	calls := srv.status.heartbeats()
	require.Len(t, calls, 2)
	require.Equal(t, first.Certificate.Leaf.SerialNumber.Text(16), calls[0].serial)
	require.Equal(t, second.Certificate.Leaf.SerialNumber.Text(16), calls[1].serial)
}

func TestClientTimesOutHungCalls(t *testing.T) {
	t.Parallel()

	srv := startServer(t, "")
	srv.status.hang = true
	client := newClient(t, srv)
	client.CallTimeout = 200 * time.Millisecond

	start := time.Now()
	err := client.Heartbeat(t.Context(), "acme", siteCredentials(t, srv.env, "acme", "1"), "v1")

	require.Equal(t, codes.DeadlineExceeded, status.Code(err), "error: %v", err)
	require.Less(t, time.Since(start), 5*time.Second)
}

func TestClientReturnsRejections(t *testing.T) {
	t.Parallel()

	srv := startServer(t, "site acmeco/acme\n")
	client := newClient(t, srv)

	err := client.Heartbeat(t.Context(), "acme", siteCredentials(t, srv.env, "acme", "1"), "v1")

	// The data plane checks the denylist at the TLS handshake, so a denied
	// site never gets as far as an RPC: the call fails as Unavailable.
	require.Equal(t, codes.Unavailable, status.Code(err), "error: %v", err)
}

func (f *fakeStatus) Heartbeat(ctx context.Context, r *statusv1.HeartbeatRequest) (*statusv1.HeartbeatResponse, error) {
	if f.hang {
		<-ctx.Done()
		return nil, ctx.Err()
	}

	t, _ := identity.TenantFromContext(ctx)

	var serial string
	if p, ok := peer.FromContext(ctx); ok {
		if info, ok := p.AuthInfo.(credentials.TLSInfo); ok && len(info.State.PeerCertificates) > 0 {
			serial = info.State.PeerCertificates[0].SerialNumber.Text(16)
		}
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, heartbeat{
		accountID: t.AccountID,
		siteID:    t.Principal.Name,
		version:   r.GetOperatorVersion(),
		serial:    serial,
	})

	return statusv1.HeartbeatResponse_builder{}.Build(), nil
}

func (f *fakeStatus) heartbeats() []heartbeat {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]heartbeat(nil), f.calls...)
}

func (f *fakeCertificates) Renew(ctx context.Context, r *certificates.RenewRequest) (*certificates.RenewResponse, error) {
	t, _ := identity.TenantFromContext(ctx)
	issued, err := f.signer.Sign(ctx, t.Principal.Name, r.GetCsr())
	if err != nil {
		return nil, err
	}

	return certificates.RenewResponse_builder{
		Certificate: certificates.Certificate_builder{Chain: issued.ChainPEM}.Build(),
	}.Build(), nil
}

// startServer runs a data plane stand-in: mTLS against env's root, the
// denylist in denied, and the fake services.
func startServer(t *testing.T, denied string) *testServer {
	t.Helper()

	env := servertest.NewEnv(t)
	denyFile := filepath.Join(t.TempDir(), "denied.txt")
	require.NoError(t, os.WriteFile(denyFile, []byte(denied), 0o600))

	trust, err := identity.NewTrustStore(env.RootFile, denyFile, logr.Discard())
	require.NoError(t, err)

	certFile, keyFile := env.IssuingCAFiles(t)
	issuer, err := server.NewCertificateIssuer(certFile, keyFile, time.Hour)
	require.NoError(t, err)

	fs := &fakeStatus{}
	srv, err := server.New(env.Config(t), server.Plane{
		ClientAuth:    tls.RequireAndVerifyClientCert,
		Trust:         trust,
		Authenticator: identity.NewSiteAuthenticator(nil, logr.Discard()),
		Policy:        server.Policy{Tenant: identity.RequireSite},
		Register: func(r grpc.ServiceRegistrar) {
			statusv1.RegisterStatusServiceServer(r, fs)
			certificates.RegisterCertificatesServiceServer(r, &fakeCertificates{
				signer: server.NewCertificateSigner(issuer, trust, logr.Discard()),
			})
		},
		Background: []func(context.Context) error{issuer.Start},
	})
	require.NoError(t, err)

	return &testServer{addr: servertest.Start(t, srv), env: env, status: fs}
}

// newClient returns a client for srv that trusts its root.
func newClient(t *testing.T, srv *testServer) *dataplane.Client {
	t.Helper()

	c := dataplane.NewClient(srv.addr, identitytest.Pool(srv.env.Root))
	t.Cleanup(func() { require.NoError(t, c.Close()) })
	return c
}

// siteCredentials issues a certificate for site in acmeco from env's issuing
// CA and parses it as a Secret at version would hold it.
func siteCredentials(t *testing.T, env *servertest.Env, site, version string) *dataplane.Credentials {
	t.Helper()

	certPEM, keyPEM := identitytest.KeyPairPEM(t, env.Issuing.IssueSite(t, "acmeco", site))
	creds, err := dataplane.ParseCredentials(certPEM, keyPEM, version)
	require.NoError(t, err)
	return creds
}
