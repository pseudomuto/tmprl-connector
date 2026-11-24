package apiserver_test

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-logr/logr/testr"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"

	"github.com/pseudomuto/tmprl-connector/internal/apiserver"
	"github.com/pseudomuto/tmprl-connector/internal/apiserver/apiservertest"
	"github.com/pseudomuto/tmprl-connector/internal/identity"
)

// testReload is the trust reload interval for test planes, short so tests
// see denylist edits quickly.
const testReload = 20 * time.Millisecond

// mtlsPlane is a plane that only accepts service accounts over mTLS, trusting
// env's root and the denylist in denyFile (none when empty). It hosts no
// services of its own, so tests use health and reflection as probe RPCs.
func mtlsPlane(t *testing.T, env *apiservertest.Env, denyFile string) apiserver.Plane {
	t.Helper()

	trust, err := identity.NewTrustStore(env.RootFile, denyFile, testr.New(t))
	require.NoError(t, err)

	return apiserver.Plane{
		ClientAuth:    tls.RequireAndVerifyClientCert,
		Trust:         trust,
		Authenticator: identity.NewServiceAccountAuthenticator(nil),
		Policy:        apiserver.Policy{Tenant: identity.RequireAccount},
		Background: []func(context.Context) error{
			func(ctx context.Context) error {
				trust.Run(ctx, testReload)
				return nil
			},
		},
	}
}

func TestNewRejectsInvalidPlanes(t *testing.T) {
	t.Parallel()

	env := apiservertest.NewEnv(t)
	valid := mtlsPlane(t, env, "")
	users := identity.NewUserAuthenticator(nil)

	tests := []struct {
		name    string
		cfg     func(apiserver.Config) apiserver.Config
		plane   func(apiserver.Plane) apiserver.Plane
		wantErr string
	}{
		{
			name: "verifying client certificates without a trust store",
			plane: func(p apiserver.Plane) apiserver.Plane {
				p.Trust = nil
				return p
			},
			wantErr: "verifying client certificates needs a trust store",
		},
		{
			name: "a trust store without verifying client certificates",
			plane: func(p apiserver.Plane) apiserver.Plane {
				p.ClientAuth = tls.NoClientCert
				return p
			},
			wantErr: "a trust store needs a ClientAuth that verifies client certificates",
		},
		{
			name: "a ClientAuth that skips chain verification",
			plane: func(p apiserver.Plane) apiserver.Plane {
				p.ClientAuth = tls.RequireAnyClientCert
				return p
			},
			wantErr: "unsupported ClientAuth",
		},
		{
			name: "no authenticator",
			plane: func(p apiserver.Plane) apiserver.Plane {
				p.Authenticator = nil
				return p
			},
			wantErr: "an authenticator is required",
		},
		{
			name: "no tenant rule",
			plane: func(p apiserver.Plane) apiserver.Plane {
				p.Policy.Tenant = nil
				return p
			},
			wantErr: "the policy needs a Tenant rule",
		},
		{
			name: "a service that's both global-admin-only and has per-method rules",
			plane: func(p apiserver.Plane) apiserver.Plane {
				p.Policy.GlobalAdminOnly = []string{"admin.v1.AdminService"}
				p.Policy.MethodRules = map[string]map[string]func(context.Context) error{"admin.v1.AdminService": {}}
				return p
			},
			wantErr: "both global-admin-only and has per-method rules",
		},
		{
			name: "no TLS files",
			cfg: func(c apiserver.Config) apiserver.Config {
				c.CertFile, c.KeyFile = "", ""
				return c
			},
			wantErr: "CertFile and KeyFile are required",
		},
		{
			name: "a missing server certificate",
			cfg: func(c apiserver.Config) apiserver.Config {
				c.CertFile = c.CertFile + ".missing"
				return c
			},
			wantErr: "loading server certificate",
		},
		{
			name: "users only, without client certificates",
			plane: func(p apiserver.Plane) apiserver.Plane {
				return apiserver.Plane{
					ClientAuth:    tls.NoClientCert,
					Authenticator: users,
					Policy:        apiserver.Policy{Tenant: identity.RequireAccount},
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			cfg, p := env.Config(t), valid
			if tt.cfg != nil {
				cfg = tt.cfg(cfg)
			}
			if tt.plane != nil {
				p = tt.plane(p)
			}

			srv, err := apiserver.New(cfg, p)
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			require.NotNil(t, srv)
		})
	}
}

func TestServerRequestsClientCertificatesOnlyWithATrustStore(t *testing.T) {
	t.Parallel()

	env := apiservertest.NewEnv(t)
	usersOnly := apiserver.Plane{
		ClientAuth:    tls.NoClientCert,
		Authenticator: identity.NewUserAuthenticator(nil),
		Policy:        apiserver.Policy{Tenant: identity.RequireAccount},
	}
	optionalCerts := mtlsPlane(t, env, "")
	optionalCerts.ClientAuth = tls.VerifyClientCertIfGiven

	tests := []struct {
		name      string
		plane     apiserver.Plane
		wantAsked bool
		wantCode  codes.Code
	}{
		{
			// The handshake succeeds; the RPC then fails for want of a token.
			name:     "without a trust store, the server never asks",
			plane:    usersOnly,
			wantCode: codes.Unauthenticated,
		},
		{
			name:      "with a trust store, the server asks and the certificate authenticates",
			plane:     optionalCerts,
			wantAsked: true,
			wantCode:  codes.OK,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			srv, err := apiserver.New(env.Config(t), tt.plane)
			require.NoError(t, err)
			addr := apiservertest.Start(t, srv)

			var asked atomic.Bool
			clientTLS := env.ClientTLS(nil)
			clientTLS.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
				asked.Store(true)
				return env.AccountClient(t), nil
			}

			_, err = healthpb.NewHealthClient(apiservertest.Dial(t, addr, clientTLS)).
				Check(t.Context(), &healthpb.HealthCheckRequest{})

			require.Equal(t, tt.wantCode, status.Code(err), "error: %v", err)
			require.Equal(t, tt.wantAsked, asked.Load())
		})
	}
}

func TestServerStopsWhenABackgroundTaskFails(t *testing.T) {
	t.Parallel()

	env := apiservertest.NewEnv(t)
	boom := errors.New("watching something failed")
	p := mtlsPlane(t, env, "")
	p.Background = append(p.Background, func(context.Context) error { return boom })

	srv, err := apiserver.New(env.Config(t), p)
	require.NoError(t, err)
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)

	done := make(chan error, 1)
	go func() { done <- srv.Serve(t.Context(), lis) }()

	select {
	case err := <-done:
		require.ErrorIs(t, err, boom)
	case <-time.After(5 * time.Second):
		require.FailNow(t, "Serve should return when a background task fails")
	}
}

// writeFile writes contents to name in a fresh temp dir and returns its path.
func writeFile(t *testing.T, name, contents string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), name)
	require.NoError(t, os.WriteFile(path, []byte(contents), 0o600))
	return path
}
