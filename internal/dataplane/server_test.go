package dataplane_test

import (
	"crypto/tls"
	"os"
	"path/filepath"
	"testing"
	"time"

	"buf.build/gen/go/bufbuild/protovalidate/protocolbuffers/go/buf/validate"
	"github.com/go-logr/logr/testr"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/pseudomuto/tmprl-connector/dataplane/certificates/v1"
	"github.com/pseudomuto/tmprl-connector/dataplane/sites/v1"
	"github.com/pseudomuto/tmprl-connector/internal/apiserver/apiservertest"
	"github.com/pseudomuto/tmprl-connector/internal/dataplane"
	"github.com/pseudomuto/tmprl-connector/internal/identity/identitytest"
)

// assertionAudience is the audience test servers accept assertions for.
const assertionAudience = "https://localhost:9443"

// The trust and authorization rules themselves are tested in identity and
// apiserver. These tests check that the data plane is wired to serve service
// accounts only, over mTLS or assertions, with its trust hooks installed.

func TestServerServesRegisterOverMTLS(t *testing.T) {
	t.Parallel()

	env := apiservertest.NewEnv(t)
	addr := startServer(t, config(t, env))

	requireAccepted(t, apiservertest.Dial(t, addr, env.ClientTLS(env.AccountClient(t))))
}

func TestServerRejectsClientWithoutCertificate(t *testing.T) {
	t.Parallel()

	env := apiservertest.NewEnv(t)
	addr := startServer(t, config(t, env)) // mTLS only

	requireRejected(t, apiservertest.Dial(t, addr, env.ClientTLS(nil)))
}

func TestServerAuthorizesCallers(t *testing.T) {
	t.Parallel()

	env := apiservertest.NewEnv(t)
	issuers := apiservertest.NewIssuers(t)
	cfg := withIssuance(t, env, config(t, env))
	cfg.ServiceAccountAssertionAudience = assertionAudience
	addr := startServer(t, cfg)

	tests := []struct {
		name         string
		cert         bool
		token        func(*testing.T) string
		wantRegister codes.Code
		wantRenew    codes.Code
	}{
		{name: "a service account over mTLS", cert: true, wantRegister: codes.OK, wantRenew: codes.OK},
		{
			name: "a service account assertion",
			token: func(t *testing.T) string {
				return identitytest.SignAssertion(t, *env.AccountClient(t), assertionAudience, nil, nil)
			},
			wantRegister: codes.OK,
			wantRenew:    codes.OK,
		},
		{
			name:         "an account admin's token",
			token:        func(t *testing.T) string { return issuers.AccountAdmin(t) },
			wantRegister: codes.Unauthenticated,
			wantRenew:    codes.Unauthenticated,
		},
		{
			name:         "a global admin's token",
			token:        func(t *testing.T) string { return issuers.GlobalAdmin(t) },
			wantRegister: codes.Unauthenticated,
			wantRenew:    codes.Unauthenticated,
		},
		{name: "neither a certificate nor a token", wantRegister: codes.Unauthenticated, wantRenew: codes.Unauthenticated},
		{
			name: "a certificate and an assertion together",
			cert: true,
			token: func(t *testing.T) string {
				return identitytest.SignAssertion(t, *env.AccountClient(t), assertionAudience, nil, nil)
			},
			wantRegister: codes.Unauthenticated,
			wantRenew:    codes.Unauthenticated,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			clientTLS := env.ClientTLS(nil)
			if tt.cert {
				clientTLS = env.ClientTLS(env.AccountClient(t))
			}
			conn := apiservertest.Dial(t, addr, clientTLS)

			ctx := t.Context()
			if tt.token != nil {
				ctx = apiservertest.TokenContext(t, tt.token(t))
			}

			_, err := sites.NewSitesServiceClient(conn).Register(ctx, &sites.RegisterRequest{Id: "gcp-us-east1-001"})
			require.Equal(t, tt.wantRegister, status.Code(err), "Register error: %v", err)

			csr, _ := identitytest.NewCSR(t)
			_, err = certificates.NewCertificatesServiceClient(conn).Renew(ctx, &certificates.RenewRequest{Csr: csr})
			require.Equal(t, tt.wantRenew, status.Code(err), "Renew error: %v", err)
		})
	}
}

func TestServerValidatesRequests(t *testing.T) {
	t.Parallel()

	env := apiservertest.NewEnv(t)
	addr := startServer(t, config(t, env))
	conn := apiservertest.Dial(t, addr, env.ClientTLS(env.AccountClient(t)))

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

func TestServerRejectsDeniedServiceAccount(t *testing.T) {
	t.Parallel()

	env := apiservertest.NewEnv(t)
	otherLeaf := env.Issuing.IssueServiceAccount(t, "acmeco", "other")

	cfg := config(t, env)
	cfg.DenylistFile = writeFile(t, "denied.txt", "service-account acmeco/acme\n")
	addr := startServer(t, cfg)

	requireRejected(t, apiservertest.Dial(t, addr, env.ClientTLS(env.AccountClient(t))))
	requireAccepted(t, apiservertest.Dial(t, addr, env.ClientTLS(&otherLeaf)))
}

func TestServerAcceptsClientsUnderRotatedRoot(t *testing.T) {
	t.Parallel()

	env := apiservertest.NewEnv(t)
	cfg := config(t, env)
	cfg.TrustReloadInterval = 20 * time.Millisecond
	addr := startServer(t, cfg)

	newRoot := identitytest.NewRoot(t, "new root")
	newLeaf := newRoot.NewIssuingCA(t, "new issuing").IssueServiceAccount(t, "initech", "initech")
	// The client must trust whichever root signed the server cert, which is
	// still the old one.
	newClient := &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: identitytest.Pool(env.Root), Certificates: []tls.Certificate{newLeaf}}

	// A new connection (and so a new handshake) per attempt, since reloads only
	// affect new connections.
	succeeds := func() bool {
		_, err := sites.NewSitesServiceClient(apiservertest.Dial(t, addr, newClient)).
			Register(t.Context(), &sites.RegisterRequest{Id: "gcp-us-east1-001"})
		return err == nil
	}

	require.False(t, succeeds(), "client under an unknown root should be rejected before the reload")
	identitytest.WriteCAs(t, env.RootFile, env.Root, newRoot)
	require.Eventually(t, succeeds, 2*time.Second, 20*time.Millisecond)
}

func TestNewServerRejectsBadConfig(t *testing.T) {
	t.Parallel()

	env := apiservertest.NewEnv(t)
	notPEM := writeFile(t, "not-a-ca.pem", "definitely not PEM")

	tests := []struct {
		name    string
		cfg     func(dataplane.Config) dataplane.Config
		wantErr string
	}{
		{
			name: "no client CA",
			cfg: func(c dataplane.Config) dataplane.Config {
				c.ClientCAFile = ""
				return c
			},
			wantErr: "ClientCAFile is required",
		},
		{
			name: "a client CA file with no certificates",
			cfg: func(c dataplane.Config) dataplane.Config {
				c.ClientCAFile = notPEM
				return c
			},
			wantErr: "no PEM certificates found",
		},
		{
			name: "no TLS files",
			cfg: func(c dataplane.Config) dataplane.Config {
				c.CertFile, c.KeyFile = "", ""
				return c
			},
			wantErr: "CertFile and KeyFile are required",
		},
		{
			name: "an issuing CA certificate without its key",
			cfg: func(c dataplane.Config) dataplane.Config {
				c = withIssuance(t, env, c)
				c.ServiceAccountCAKeyFile = ""
				return c
			},
			wantErr: "must be set together",
		},
		{
			name: "an assertion audience with surrounding whitespace",
			cfg: func(c dataplane.Config) dataplane.Config {
				c.ServiceAccountAssertionAudience = " aud "
				return c
			},
			wantErr: "configuring service account assertions",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			srv, err := dataplane.NewServer(tt.cfg(config(t, env)))

			require.Nil(t, srv)
			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}

// config returns a data plane config, mTLS only, using env's certificates.
func config(t *testing.T, env *apiservertest.Env) dataplane.Config {
	t.Helper()

	return dataplane.Config{
		CertFile:        env.ServerCertFile,
		KeyFile:         env.ServerKeyFile,
		ClientCAFile:    env.RootFile,
		Logger:          testr.New(t),
		ShutdownTimeout: 5 * time.Second,
	}
}

// withIssuance returns cfg with env's issuing CA configured for renewing
// service account certificates.
func withIssuance(t *testing.T, env *apiservertest.Env, cfg dataplane.Config) dataplane.Config {
	t.Helper()

	cfg.ServiceAccountCACertFile, cfg.ServiceAccountCAKeyFile = env.IssuingCAFiles(t)
	return cfg
}

// startServer builds the data plane from cfg and runs it for the duration of
// the test.
func startServer(t *testing.T, cfg dataplane.Config) string {
	t.Helper()

	srv, err := dataplane.NewServer(cfg)
	require.NoError(t, err)
	return apiservertest.Start(t, srv)
}

// requireRejected asserts that an RPC on conn fails at the TLS handshake.
func requireRejected(t *testing.T, conn *grpc.ClientConn) {
	t.Helper()

	_, err := sites.NewSitesServiceClient(conn).Register(t.Context(), &sites.RegisterRequest{Id: "gcp-us-east1-001"})
	require.Equal(t, codes.Unavailable, status.Code(err), "want a failed handshake; error: %v", err)
}

// requireAccepted asserts that an RPC on conn succeeds.
func requireAccepted(t *testing.T, conn *grpc.ClientConn) {
	t.Helper()

	_, err := sites.NewSitesServiceClient(conn).Register(t.Context(), &sites.RegisterRequest{Id: "gcp-us-east1-001"})
	require.NoError(t, err)
}

// writeFile writes contents to name in a fresh temp dir and returns its path.
func writeFile(t *testing.T, name, contents string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), name)
	require.NoError(t, os.WriteFile(path, []byte(contents), 0o600))
	return path
}
