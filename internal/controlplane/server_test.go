package controlplane_test

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-logr/logr/funcr"
	"github.com/go-logr/logr/testr"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/pseudomuto/tmprl-connector/controlplane/accounts/v1"
	"github.com/pseudomuto/tmprl-connector/controlplane/serviceaccounts/v1"
	"github.com/pseudomuto/tmprl-connector/internal/apiserver/apiservertest"
	"github.com/pseudomuto/tmprl-connector/internal/controlplane"
	"github.com/pseudomuto/tmprl-connector/internal/identity/identitytest"
)

// The trust and authorization rules themselves are tested in identity and
// apiserver. These tests check that the control plane is wired to serve users
// only, with the right rule on each service.

func TestServerAuthorizesCallers(t *testing.T) {
	t.Parallel()

	env := apiservertest.NewEnv(t)
	issuers := apiservertest.NewIssuers(t)
	addr := startServer(t, withIssuance(t, env, config(t, env, issuers)))

	assertion := identitytest.SignAssertion(t, *env.AccountClient(t), "https://localhost:9443", nil, nil)

	tests := []struct {
		name         string
		cert         bool
		token        string
		wantAccounts codes.Code // AccountsService.Create is a stub, so getting through means Unimplemented
		wantIssue    codes.Code
	}{
		{name: "an account user", token: issuers.AccountUser(t), wantAccounts: codes.PermissionDenied, wantIssue: codes.PermissionDenied},
		{name: "an account admin", token: issuers.AccountAdmin(t), wantAccounts: codes.PermissionDenied, wantIssue: codes.OK},
		{name: "a global admin", token: issuers.GlobalAdmin(t), wantAccounts: codes.Unimplemented, wantIssue: codes.PermissionDenied},
		{name: "neither a certificate nor a token", wantAccounts: codes.Unauthenticated, wantIssue: codes.Unauthenticated},
		{
			// The server never asks for it, so the certificate isn't even sent.
			name:         "a service account's client certificate",
			cert:         true,
			wantAccounts: codes.Unauthenticated,
			wantIssue:    codes.Unauthenticated,
		},
		{
			name:         "a service account assertion",
			token:        assertion,
			wantAccounts: codes.Unauthenticated,
			wantIssue:    codes.Unauthenticated,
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
			if tt.token != "" {
				ctx = apiservertest.TokenContext(t, tt.token)
			}

			_, err := accounts.NewAccountsServiceClient(conn).Create(ctx, &accounts.CreateRequest{Name: "Acme Corp"})
			require.Equal(t, tt.wantAccounts, status.Code(err), "AccountsService error: %v", err)

			csr, _ := identitytest.NewCSR(t)
			_, err = serviceaccounts.NewServiceAccountsServiceClient(conn).
				IssueCertificate(ctx, &serviceaccounts.IssueCertificateRequest{Name: "ci", Csr: csr})
			require.Equal(t, tt.wantIssue, status.Code(err), "IssueCertificate error: %v", err)
		})
	}
}

func TestServerIgnoresAClientCertificateAlongsideAToken(t *testing.T) {
	t.Parallel()

	env := apiservertest.NewEnv(t)
	issuers := apiservertest.NewIssuers(t)
	addr := startServer(t, withIssuance(t, env, config(t, env, issuers)))

	// A data plane client would reject this pair; the control plane never
	// sees the certificate, so only the token counts.
	conn := apiservertest.Dial(t, addr, env.ClientTLS(env.AccountClient(t)))
	csr, _ := identitytest.NewCSR(t)
	_, err := serviceaccounts.NewServiceAccountsServiceClient(conn).IssueCertificate(
		apiservertest.TokenContext(t, issuers.AccountAdmin(t)), &serviceaccounts.IssueCertificateRequest{Name: "ci", Csr: csr})

	require.NoError(t, err)
}

func TestServerLogsTokenCallers(t *testing.T) {
	t.Parallel()

	env := apiservertest.NewEnv(t)
	issuers := apiservertest.NewIssuers(t)

	var (
		mu    sync.Mutex
		lines []string
	)
	cfg := withIssuance(t, env, config(t, env, issuers))
	cfg.Logger = funcr.New(func(prefix, args string) {
		mu.Lock()
		defer mu.Unlock()
		lines = append(lines, args)
	}, funcr.Options{})
	addr := startServer(t, cfg)

	csr, _ := identitytest.NewCSR(t)
	_, err := serviceaccounts.NewServiceAccountsServiceClient(apiservertest.Dial(t, addr, env.ClientTLS(nil))).IssueCertificate(
		apiservertest.TokenContext(t, issuers.AccountAdmin(t)), &serviceaccounts.IssueCertificateRequest{Name: "ci", Csr: csr})
	require.NoError(t, err)

	want := []string{
		`"account"="acmeco"`,
		`"principalKind"="user"`,
		`"principal"="owner"`,
		`"roles"="member|admin"`,
	}
	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		for _, line := range lines {
			if !strings.Contains(line, `"msg"="finished call"`) ||
				!strings.Contains(line, "serviceaccounts.v1.ServiceAccountsService") {
				continue
			}
			for _, w := range want {
				if !strings.Contains(line, w) {
					return false
				}
			}
			return true
		}
		return false
	}, 2*time.Second, 10*time.Millisecond, "no RPC log line with %v; lines: %v", want, lines)
}

func TestNewServerRejectsBadConfig(t *testing.T) {
	t.Parallel()

	env := apiservertest.NewEnv(t)
	issuers := apiservertest.NewIssuers(t)
	notADenylist := filepath.Join(t.TempDir(), "denied.txt")
	require.NoError(t, os.WriteFile(notADenylist, []byte("not a fingerprint\n"), 0o600))

	tests := []struct {
		name    string
		cfg     func(controlplane.Config) controlplane.Config
		wantErr string
	}{
		{
			name: "no OIDC issuers",
			cfg: func(c controlplane.Config) controlplane.Config {
				c.OIDCIssuersFile = ""
				return c
			},
			wantErr: "OIDCIssuersFile is required",
		},
		{
			name: "no TLS files",
			cfg: func(c controlplane.Config) controlplane.Config {
				c.CertFile, c.KeyFile = "", ""
				return c
			},
			wantErr: "CertFile and KeyFile are required",
		},
		{
			name: "a missing server certificate",
			cfg: func(c controlplane.Config) controlplane.Config {
				c.CertFile = filepath.Join(t.TempDir(), "missing.pem")
				return c
			},
			wantErr: "loading server certificate",
		},
		{
			name: "a malformed denylist",
			cfg: func(c controlplane.Config) controlplane.Config {
				c.DenylistFile = notADenylist
				return c
			},
			wantErr: "loading denylist",
		},
		{
			name: "an issuing CA certificate without its key",
			cfg: func(c controlplane.Config) controlplane.Config {
				c = withIssuance(t, env, c)
				c.ServiceAccountCAKeyFile = ""
				return c
			},
			wantErr: "must be set together",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			srv, err := controlplane.NewServer(tt.cfg(config(t, env, issuers)))

			require.Nil(t, srv)
			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}

// config returns a control plane config using env's server certificate and
// issuers' OIDC issuers.
func config(t *testing.T, env *apiservertest.Env, issuers *apiservertest.Issuers) controlplane.Config {
	t.Helper()

	return controlplane.Config{
		CertFile:        env.ServerCertFile,
		KeyFile:         env.ServerKeyFile,
		OIDCIssuersFile: issuers.File,
		OIDCHTTPClient:  issuers.HTTPClient(),
		Logger:          testr.New(t),
		ShutdownTimeout: 5 * time.Second,
	}
}

// withIssuance returns cfg with env's issuing CA configured for issuing
// service account certificates.
func withIssuance(t *testing.T, env *apiservertest.Env, cfg controlplane.Config) controlplane.Config {
	t.Helper()

	cfg.ServiceAccountCACertFile, cfg.ServiceAccountCAKeyFile = env.IssuingCAFiles(t)
	return cfg
}

// startServer builds the control plane from cfg and runs it for the duration
// of the test.
func startServer(t *testing.T, cfg controlplane.Config) string {
	t.Helper()

	srv, err := controlplane.NewServer(cfg)
	require.NoError(t, err)
	return apiservertest.Start(t, srv)
}
