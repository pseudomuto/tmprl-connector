package api_test

import (
	"crypto/tls"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"buf.build/gen/go/bufbuild/protovalidate/protocolbuffers/go/buf/validate"
	"github.com/go-logr/logr/testr"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/pseudomuto/tmprl-connector/dataplane/api/certificates/v1"
	statusv1 "github.com/pseudomuto/tmprl-connector/dataplane/api/status/v1"
	"github.com/pseudomuto/tmprl-connector/dataplane/internal/api"
	"github.com/pseudomuto/tmprl-connector/internal/identity/identitytest"
	"github.com/pseudomuto/tmprl-connector/internal/server/servertest"
)

// assertionAudience is the audience test servers accept assertions for.
const assertionAudience = "https://localhost:9443"

// The trust and authorization rules themselves are tested in identity and
// server. These tests check that the data plane is wired to serve sites only,
// over mTLS or assertions, with its trust hooks installed.

func TestServerServesHeartbeatsOverMTLS(t *testing.T) {
	t.Parallel()

	env := servertest.NewEnv(t)
	addr := startServer(t, config(t, env))

	requireAccepted(t, servertest.Dial(t, addr, env.ClientTLS(env.AccountClient(t))))
}

func TestServerRateLimitsEachSite(t *testing.T) {
	t.Parallel()

	env := servertest.NewEnv(t)
	cfg := config(t, env)
	cfg.RateLimitPerSecond = 0.0001
	cfg.RateLimitBurst = 2
	addr := startServer(t, cfg)

	noisy := servertest.Dial(t, addr, env.ClientTLS(new(env.Issuing.IssueSite(t, "acmeco", "noisy"))))
	requireAccepted(t, noisy)
	requireAccepted(t, noisy)
	_, err := statusv1.NewStatusServiceClient(noisy).Heartbeat(t.Context(), statusv1.HeartbeatRequest_builder{}.Build())
	require.Equal(t, codes.ResourceExhausted, status.Code(err), "error: %v", err)

	requireAccepted(t, servertest.Dial(t, addr, env.ClientTLS(new(env.Issuing.IssueSite(t, "acmeco", "quiet")))))
}

func TestServerWithoutARateIsNotLimited(t *testing.T) {
	t.Parallel()

	env := servertest.NewEnv(t)
	addr := startServer(t, config(t, env))

	conn := servertest.Dial(t, addr, env.ClientTLS(env.AccountClient(t)))
	for range 50 {
		requireAccepted(t, conn)
	}
}

func TestServerRejectsClientWithoutCertificate(t *testing.T) {
	t.Parallel()

	env := servertest.NewEnv(t)
	addr := startServer(t, config(t, env)) // mTLS only

	requireRejected(t, servertest.Dial(t, addr, env.ClientTLS(nil)))
}

func TestServerAuthorizesCallers(t *testing.T) {
	t.Parallel()

	env := servertest.NewEnv(t)
	broker := servertest.NewBroker(t)
	cfg := withIssuance(t, env, config(t, env))
	cfg.SiteAssertionAudience = assertionAudience
	addr := startServer(t, cfg)

	tests := []struct {
		name          string
		cert          bool
		token         func(*testing.T) string
		wantHeartbeat codes.Code
		wantRenew     codes.Code
	}{
		{name: "a site over mTLS", cert: true, wantHeartbeat: codes.OK, wantRenew: codes.OK},
		{
			name: "a site assertion",
			token: func(t *testing.T) string {
				return identitytest.SignAssertion(t, *env.AccountClient(t), assertionAudience, nil, nil)
			},
			wantHeartbeat: codes.OK,
			wantRenew:     codes.OK,
		},
		{
			name:          "an account admin's token",
			token:         func(t *testing.T) string { return broker.AccountAdmin(t) },
			wantHeartbeat: codes.Unauthenticated,
			wantRenew:     codes.Unauthenticated,
		},
		{
			name:          "a global admin's token",
			token:         func(t *testing.T) string { return broker.GlobalAdmin(t) },
			wantHeartbeat: codes.Unauthenticated,
			wantRenew:     codes.Unauthenticated,
		},
		{name: "neither a certificate nor a token", wantHeartbeat: codes.Unauthenticated, wantRenew: codes.Unauthenticated},
		{
			name: "a certificate and an assertion together",
			cert: true,
			token: func(t *testing.T) string {
				return identitytest.SignAssertion(t, *env.AccountClient(t), assertionAudience, nil, nil)
			},
			wantHeartbeat: codes.Unauthenticated,
			wantRenew:     codes.Unauthenticated,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			clientTLS := env.ClientTLS(nil)
			if tt.cert {
				clientTLS = env.ClientTLS(env.AccountClient(t))
			}
			conn := servertest.Dial(t, addr, clientTLS)

			ctx := t.Context()
			if tt.token != nil {
				ctx = servertest.TokenContext(t, tt.token(t))
			}

			_, err := statusv1.NewStatusServiceClient(conn).Heartbeat(ctx, statusv1.HeartbeatRequest_builder{}.Build())
			require.Equal(t, tt.wantHeartbeat, status.Code(err), "Heartbeat error: %v", err)

			csr, _ := identitytest.NewCSR(t)
			_, err = certificates.NewCertificatesServiceClient(conn).Renew(ctx, certificates.RenewRequest_builder{Csr: csr}.Build())
			require.Equal(t, tt.wantRenew, status.Code(err), "Renew error: %v", err)
		})
	}
}

func TestServerValidatesRequests(t *testing.T) {
	t.Parallel()

	env := servertest.NewEnv(t)
	addr := startServer(t, config(t, env))
	conn := servertest.Dial(t, addr, env.ClientTLS(env.AccountClient(t)))

	resp, err := statusv1.NewStatusServiceClient(conn).Heartbeat(t.Context(),
		statusv1.HeartbeatRequest_builder{OperatorVersion: new(strings.Repeat("v", 65))}.Build())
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
	require.Equal(t, "operator_version", violations.GetViolations()[0].GetField().GetElements()[0].GetFieldName())
}

func TestServerRejectsDeniedSite(t *testing.T) {
	t.Parallel()

	env := servertest.NewEnv(t)
	otherLeaf := env.Issuing.IssueSite(t, "acmeco", "other")

	cfg := config(t, env)
	cfg.DenylistFile = writeFile(t, "denied.txt", "site acmeco/acme\n")
	addr := startServer(t, cfg)

	requireRejected(t, servertest.Dial(t, addr, env.ClientTLS(env.AccountClient(t))))
	requireAccepted(t, servertest.Dial(t, addr, env.ClientTLS(&otherLeaf)))
}

func TestServerAcceptsClientsUnderRotatedRoot(t *testing.T) {
	t.Parallel()

	env := servertest.NewEnv(t)
	cfg := config(t, env)
	cfg.TrustReloadInterval = 20 * time.Millisecond
	addr := startServer(t, cfg)

	newRoot := identitytest.NewRoot(t, "new root")
	newLeaf := newRoot.NewIssuingCA(t, "new issuing").IssueSite(t, "initech", "initech")
	// The client must trust whichever root signed the server cert, which is
	// still the old one.
	newClient := &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: identitytest.Pool(env.Root), Certificates: []tls.Certificate{newLeaf}}

	// A new connection (and so a new handshake) per attempt, since reloads only
	// affect new connections.
	succeeds := func() bool {
		_, err := statusv1.NewStatusServiceClient(servertest.Dial(t, addr, newClient)).Heartbeat(t.Context(), statusv1.HeartbeatRequest_builder{}.Build())
		return err == nil
	}

	require.False(t, succeeds(), "client under an unknown root should be rejected before the reload")
	identitytest.WriteCAs(t, env.RootFile, env.Root, newRoot)
	require.Eventually(t, succeeds, 2*time.Second, 20*time.Millisecond)
}

func TestNewServerRejectsBadConfig(t *testing.T) {
	t.Parallel()

	env := servertest.NewEnv(t)
	notPEM := writeFile(t, "not-a-ca.pem", "definitely not PEM")

	tests := []struct {
		name    string
		cfg     func(api.Config) api.Config
		wantErr string
	}{
		{
			name: "no client CA",
			cfg: func(c api.Config) api.Config {
				c.ClientCAFile = ""
				return c
			},
			wantErr: "ClientCAFile is required",
		},
		{
			name: "a client CA file with no certificates",
			cfg: func(c api.Config) api.Config {
				c.ClientCAFile = notPEM
				return c
			},
			wantErr: "no PEM certificates found",
		},
		{
			name: "no heartbeat sink",
			cfg: func(c api.Config) api.Config {
				c.Heartbeats = nil
				return c
			},
			wantErr: "config Heartbeats is required",
		},
		{
			name: "no report sink",
			cfg: func(c api.Config) api.Config {
				c.Reports = nil
				return c
			},
			wantErr: "config Reports is required",
		},
		{
			name: "no TLS files",
			cfg: func(c api.Config) api.Config {
				c.CertFile, c.KeyFile = "", ""
				return c
			},
			wantErr: "CertFile and KeyFile are required",
		},
		{
			name: "an issuing CA certificate without its key",
			cfg: func(c api.Config) api.Config {
				c = withIssuance(t, env, c)
				c.SiteCAKeyFile = ""
				return c
			},
			wantErr: "must be set together",
		},
		{
			name: "an assertion audience with surrounding whitespace",
			cfg: func(c api.Config) api.Config {
				c.SiteAssertionAudience = " aud "
				return c
			},
			wantErr: "configuring site assertions",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			srv, err := api.NewServer(tt.cfg(config(t, env)))

			require.Nil(t, srv)
			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}

// config returns a data plane config, mTLS only, using env's certificates.
func config(t *testing.T, env *servertest.Env) api.Config {
	t.Helper()

	return api.Config{
		CertFile:        env.ServerCertFile,
		KeyFile:         env.ServerKeyFile,
		ClientCAFile:    env.RootFile,
		Heartbeats:      &fakeHeartbeats{},
		Reports:         &fakeReports{},
		Logger:          testr.New(t),
		ShutdownTimeout: 5 * time.Second,
	}
}

// withIssuance returns cfg with env's issuing CA configured for renewing
// site certificates.
func withIssuance(t *testing.T, env *servertest.Env, cfg api.Config) api.Config {
	t.Helper()

	cfg.SiteCACertFile, cfg.SiteCAKeyFile = env.IssuingCAFiles(t)
	return cfg
}

// startServer builds the data plane from cfg and runs it for the duration of
// the test.
func startServer(t *testing.T, cfg api.Config) string {
	t.Helper()

	srv, err := api.NewServer(cfg)
	require.NoError(t, err)
	return servertest.Start(t, srv)
}

// requireRejected asserts that an RPC on conn fails at the TLS handshake.
func requireRejected(t *testing.T, conn *grpc.ClientConn) {
	t.Helper()

	_, err := statusv1.NewStatusServiceClient(conn).Heartbeat(t.Context(), statusv1.HeartbeatRequest_builder{}.Build())
	require.Equal(t, codes.Unavailable, status.Code(err), "want a failed handshake; error: %v", err)
}

// requireAccepted asserts that an RPC on conn succeeds.
func requireAccepted(t *testing.T, conn *grpc.ClientConn) {
	t.Helper()

	_, err := statusv1.NewStatusServiceClient(conn).Heartbeat(t.Context(), statusv1.HeartbeatRequest_builder{}.Build())
	require.NoError(t, err)
}

// writeFile writes contents to name in a fresh temp dir and returns its path.
func writeFile(t *testing.T, name, contents string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), name)
	require.NoError(t, os.WriteFile(path, []byte(contents), 0o600))
	return path
}

//go:fix inline
