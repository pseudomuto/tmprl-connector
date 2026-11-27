package api_test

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

	"github.com/pseudomuto/tmprl-connector/controlplane/api/accounts/v1"
	identityv1 "github.com/pseudomuto/tmprl-connector/controlplane/api/identity/v1"
	"github.com/pseudomuto/tmprl-connector/controlplane/api/identityadmin/v1"
	"github.com/pseudomuto/tmprl-connector/controlplane/api/serviceaccounts/v1"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/api"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/dex/dextest"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store/storetest"
	"github.com/pseudomuto/tmprl-connector/internal/identity/identitytest"
	"github.com/pseudomuto/tmprl-connector/internal/server/servertest"
)

// The trust and authorization rules themselves are tested in identity and
// server. These tests check that the control plane is wired to serve users
// only, with the right rule on each service.

func TestMain(m *testing.M) {
	// Dex's container wraps Postgres's, which wraps the tests.
	os.Exit(dextest.RunWith(func() int { return storetest.Run(m) }))
}

func TestServerAuthorizesCallers(t *testing.T) {
	t.Parallel()

	env := servertest.NewEnv(t)
	issuers := servertest.NewIssuers(t)
	addr := startServer(t, withIssuance(t, env, config(t, env, issuers)))

	assertion := identitytest.SignAssertion(t, *env.AccountClient(t), "https://localhost:9443", nil, nil)

	tests := []struct {
		name               string
		cert               bool
		token              string
		wantAccounts       codes.Code
		wantIssue          codes.Code
		wantProviders      codes.Code
		wantAdminProviders codes.Code
	}{
		{
			name:               "an account user",
			token:              issuers.AccountUser(t),
			wantAccounts:       codes.PermissionDenied,
			wantIssue:          codes.PermissionDenied,
			wantProviders:      codes.PermissionDenied,
			wantAdminProviders: codes.PermissionDenied,
		},
		{
			name:               "an account admin",
			token:              issuers.AccountAdmin(t),
			wantAccounts:       codes.PermissionDenied,
			wantIssue:          codes.OK,
			wantProviders:      codes.OK,
			wantAdminProviders: codes.PermissionDenied,
		},
		{
			// A global admin is an admin of the platform account, so it
			// issues for, and manages the providers of, that account.
			name:               "a global admin",
			token:              issuers.GlobalAdmin(t),
			wantAccounts:       codes.OK,
			wantIssue:          codes.OK,
			wantProviders:      codes.OK,
			wantAdminProviders: codes.OK,
		},
		{
			name:               "neither a certificate nor a token",
			wantAccounts:       codes.Unauthenticated,
			wantIssue:          codes.Unauthenticated,
			wantProviders:      codes.Unauthenticated,
			wantAdminProviders: codes.Unauthenticated,
		},
		{
			// The server never asks for it, so the certificate isn't even sent.
			name:               "a service account's client certificate",
			cert:               true,
			wantAccounts:       codes.Unauthenticated,
			wantIssue:          codes.Unauthenticated,
			wantProviders:      codes.Unauthenticated,
			wantAdminProviders: codes.Unauthenticated,
		},
		{
			name:               "a service account assertion",
			token:              assertion,
			wantAccounts:       codes.Unauthenticated,
			wantIssue:          codes.Unauthenticated,
			wantProviders:      codes.Unauthenticated,
			wantAdminProviders: codes.Unauthenticated,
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
			if tt.token != "" {
				ctx = servertest.TokenContext(t, tt.token)
			}

			_, err := accounts.NewAccountsServiceClient(conn).Create(ctx, accounts.CreateRequest_builder{Name: new("Acme Corp")}.Build())
			require.Equal(t, tt.wantAccounts, status.Code(err), "AccountsService error: %v", err)

			csr, _ := identitytest.NewCSR(t)
			_, err = serviceaccounts.NewServiceAccountsServiceClient(conn).
				IssueCertificate(ctx, serviceaccounts.IssueCertificateRequest_builder{Name: new("ci"), Csr: csr}.Build())
			require.Equal(t, tt.wantIssue, status.Code(err), "IssueCertificate error: %v", err)

			_, err = identityv1.NewIdentityServiceClient(conn).ListProviders(ctx, identityv1.ListProvidersRequest_builder{}.Build())
			require.Equal(t, tt.wantProviders, status.Code(err), "IdentityService error: %v", err)

			_, err = identityadmin.NewIdentityAdminServiceClient(conn).
				ListProviders(ctx, identityadmin.ListProvidersRequest_builder{AccountId: new(acmeAccountID)}.Build())
			require.Equal(t, tt.wantAdminProviders, status.Code(err), "IdentityAdminService error: %v", err)
		})
	}
}

func TestServerIgnoresAClientCertificateAlongsideAToken(t *testing.T) {
	t.Parallel()

	env := servertest.NewEnv(t)
	issuers := servertest.NewIssuers(t)
	addr := startServer(t, withIssuance(t, env, config(t, env, issuers)))

	// A data plane client would reject this pair; the control plane never
	// sees the certificate, so only the token counts.
	conn := servertest.Dial(t, addr, env.ClientTLS(env.AccountClient(t)))
	csr, _ := identitytest.NewCSR(t)
	_, err := serviceaccounts.NewServiceAccountsServiceClient(conn).IssueCertificate(
		servertest.TokenContext(t, issuers.AccountAdmin(t)), serviceaccounts.IssueCertificateRequest_builder{Name: new("ci"), Csr: csr}.Build())

	require.NoError(t, err)
}

func TestServerLogsTokenCallers(t *testing.T) {
	t.Parallel()

	env := servertest.NewEnv(t)
	issuers := servertest.NewIssuers(t)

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
	_, err := serviceaccounts.NewServiceAccountsServiceClient(servertest.Dial(t, addr, env.ClientTLS(nil))).IssueCertificate(
		servertest.TokenContext(t, issuers.AccountAdmin(t)), serviceaccounts.IssueCertificateRequest_builder{Name: new("ci"), Csr: csr}.Build())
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

func TestNewServerRequiresABootstrappedDatabase(t *testing.T) {
	t.Parallel()

	env := servertest.NewEnv(t)
	cfg := config(t, env, servertest.NewIssuers(t))
	cfg.Store = storetest.NewStore(t) // migrated, but never bootstrapped

	srv, err := api.NewServer(cfg)

	require.Nil(t, srv)
	require.ErrorIs(t, err, store.ErrNotBootstrapped)
	require.Equal(t, 1, strings.Count(err.Error(), "run `controlplane bootstrap`"), "error: %v", err)
}

func TestNewServerRejectsBadConfig(t *testing.T) {
	t.Parallel()

	env := servertest.NewEnv(t)
	issuers := servertest.NewIssuers(t)
	notADenylist := filepath.Join(t.TempDir(), "denied.txt")
	require.NoError(t, os.WriteFile(notADenylist, []byte("not a fingerprint\n"), 0o600))

	tests := []struct {
		name    string
		cfg     func(api.Config) api.Config
		wantErr string
	}{
		{
			name: "no OIDC issuer source",
			cfg: func(c api.Config) api.Config {
				c.Issuers = nil
				return c
			},
			wantErr: "an issuer source is required",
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
			name: "a missing server certificate",
			cfg: func(c api.Config) api.Config {
				c.CertFile = filepath.Join(t.TempDir(), "missing.pem")
				return c
			},
			wantErr: "loading server certificate",
		},
		{
			name: "a malformed denylist",
			cfg: func(c api.Config) api.Config {
				c.DenylistFile = notADenylist
				return c
			},
			wantErr: "loading denylist",
		},
		{
			name: "no Dex client",
			cfg: func(c api.Config) api.Config {
				c.Dex = nil
				return c
			},
			wantErr: "a Dex client is required",
		},
		{
			name: "no store",
			cfg: func(c api.Config) api.Config {
				c.Store = nil
				return c
			},
			wantErr: "a store is required",
		},
		{
			name: "an unmigrated database",
			cfg: func(c api.Config) api.Config {
				c.Store = storetest.OpenStore(t, storetest.NewDatabase(t))
				return c
			},
			wantErr: store.ErrSchemaOutdated.Error(),
		},
		{
			name: "an issuing CA certificate without its key",
			cfg: func(c api.Config) api.Config {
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

			srv, err := api.NewServer(tt.cfg(config(t, env, issuers)))

			require.Nil(t, srv)
			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}

// config returns a control plane config using env's server certificate,
// issuers' OIDC issuers, a bootstrapped store on a new migrated database
// that has the account issuers' acme tokens belong to, and a client for the
// shared Dex.
func config(t *testing.T, env *servertest.Env, issuers *servertest.Issuers) api.Config {
	t.Helper()

	databaseURL := storetest.NewDatabase(t)
	s := storetest.OpenStore(t, databaseURL)
	_, err := s.Migrate(t.Context())
	require.NoError(t, err)
	storetest.Bootstrap(t, s)
	storetest.CreateAccount(t, databaseURL, acmeAccountID, "Acme")

	return api.Config{
		Store:           s,
		Dex:             dextest.NewClient(t),
		CertFile:        env.ServerCertFile,
		KeyFile:         env.ServerKeyFile,
		Issuers:         issuers.Source(),
		OIDCHTTPClient:  issuers.HTTPClient(),
		Logger:          testr.New(t),
		ShutdownTimeout: 5 * time.Second,
	}
}

// withIssuance returns cfg with env's issuing CA configured for issuing
// service account certificates.
func withIssuance(t *testing.T, env *servertest.Env, cfg api.Config) api.Config {
	t.Helper()

	cfg.ServiceAccountCACertFile, cfg.ServiceAccountCAKeyFile = env.IssuingCAFiles(t)
	return cfg
}

// startServer builds the control plane from cfg and runs it for the duration
// of the test.
func startServer(t *testing.T, cfg api.Config) string {
	t.Helper()

	srv, err := api.NewServer(cfg)
	require.NoError(t, err)
	return servertest.Start(t, srv)
}
