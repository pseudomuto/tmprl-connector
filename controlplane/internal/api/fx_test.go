package api_test

import (
	"net"
	"net/http"
	"testing"

	"github.com/go-logr/logr"
	"github.com/go-logr/logr/testr"
	"github.com/stretchr/testify/require"
	"go.uber.org/fx"
	"go.uber.org/fx/fxtest"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/pseudomuto/tmprl-connector/controlplane/api/accounts/v1"
	"github.com/pseudomuto/tmprl-connector/controlplane/api/serviceaccounts/v1"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/api"
	cpconfig "github.com/pseudomuto/tmprl-connector/controlplane/internal/config"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/dex/dextest"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store/storetest"
	"github.com/pseudomuto/tmprl-connector/internal/identity"
	"github.com/pseudomuto/tmprl-connector/internal/identity/identitytest"
	"github.com/pseudomuto/tmprl-connector/internal/server/servertest"
)

func TestModuleServesTheAPIAndHealthChecks(t *testing.T) {
	t.Parallel()

	env := servertest.NewEnv(t)
	issuers := servertest.NewIssuers(t)
	cfg := moduleConfig(t, env, issuers)

	app := fxtest.New(t, moduleDeps(t, cfg, issuers), api.Module)
	app.RequireStart()
	t.Cleanup(app.RequireStop)

	client := accounts.NewAccountsServiceClient(servertest.Dial(t, cfg.Listener.Addr, env.ClientTLS(nil)))
	_, err := client.Create(servertest.TokenContext(t, issuers.GlobalAdmin(t)), accounts.CreateRequest_builder{Name: new("Acme")}.Build())
	require.NoError(t, err)

	resp, err := http.Get("http://" + cfg.Health.Addr + "/readyz")
	require.NoError(t, err)
	_ = resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
}

func TestModuleAuthenticatesAgainstProvidersInTheStore(t *testing.T) {
	t.Parallel()

	env := servertest.NewEnv(t)
	issuers := servertest.NewIssuers(t)
	cfg := moduleConfig(t, env, issuers)
	app := fxtest.New(t, moduleDeps(t, cfg, issuers), api.Module)
	app.RequireStart()
	t.Cleanup(app.RequireStop)
	client := accounts.NewAccountsServiceClient(servertest.Dial(t, cfg.Listener.Addr, env.ClientTLS(nil)))
	stranger := identitytest.NewIssuer(t) // registered nowhere

	tests := []struct {
		name  string
		token string
		want  codes.Code
	}{
		{name: "a global admin of the stored platform provider", token: issuers.GlobalAdmin(t), want: codes.OK},
		{
			name:  "a token from a provider that isn't stored",
			token: stranger.Mint(t, map[string]any{"aud": servertest.Audience, "sub": "op", "groups": []string{"tmprl-platform-admins"}}),
			want:  codes.Unauthenticated,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := client.Create(servertest.TokenContext(t, tt.token), accounts.CreateRequest_builder{Name: new("Acme")}.Build())

			require.Equal(t, tt.want, status.Code(err), "err: %v", err)
		})
	}
}

func TestModuleOnlyFetchesFromPrivateHostsItAllows(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		allowed []string
		want    codes.Code
	}{
		{name: "an allowlisted in-cluster issuer is reachable", allowed: []string{"127.0.0.1"}, want: codes.OK},
		{name: "an issuer on a private address isn't", want: codes.Unauthenticated},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			env := servertest.NewEnv(t)
			issuers := servertest.NewIssuers(t)
			cfg := moduleConfig(t, env, issuers)
			cfg.OIDC.AllowedPrivateHosts = tt.allowed
			app := fxtest.New(t, moduleDeps(t, cfg, issuers), api.Module)
			app.RequireStart()
			t.Cleanup(app.RequireStop)
			client := accounts.NewAccountsServiceClient(servertest.Dial(t, cfg.Listener.Addr, env.ClientTLS(nil)))

			_, err := client.Create(servertest.TokenContext(t, issuers.GlobalAdmin(t)), accounts.CreateRequest_builder{Name: new("Acme")}.Build())

			require.Equal(t, tt.want, status.Code(err), "err: %v", err)
		})
	}
}

func TestModuleFailsToStartWhenAPortIsTaken(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		take    func(*cpconfig.Config) string // returns the address it took
		wantMsg string
	}{
		{name: "the API port", take: func(c *cpconfig.Config) string { return c.Listener.Addr }, wantMsg: "listening on"},
		{
			name:    "the health port",
			take:    func(c *cpconfig.Config) string { return c.Health.Addr },
			wantMsg: "listening for health checks on",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			issuers := servertest.NewIssuers(t)
			cfg := moduleConfig(t, servertest.NewEnv(t), issuers)
			taken, err := net.Listen("tcp", tt.take(cfg))
			require.NoError(t, err)
			t.Cleanup(func() { _ = taken.Close() })

			app := fxtest.New(t, moduleDeps(t, cfg, issuers), api.Module)
			err = app.Start(t.Context())

			require.ErrorContains(t, err, tt.wantMsg)
			require.ErrorContains(t, err, tt.take(cfg))
		})
	}
}

func TestModuleStopsServingWhenTheAppStops(t *testing.T) {
	t.Parallel()

	issuers := servertest.NewIssuers(t)
	cfg := moduleConfig(t, servertest.NewEnv(t), issuers)
	app := fxtest.New(t, moduleDeps(t, cfg, issuers), api.Module)
	app.RequireStart()
	app.RequireStop()

	for _, addr := range []string{cfg.Listener.Addr, cfg.Health.Addr} {
		conn, err := net.Dial("tcp", addr)
		if err == nil {
			_ = conn.Close()
		}
		require.Error(t, err, "%s still accepts connections after the app stopped", addr)
	}
}

func TestModuleServesServiceAccountsOnlyWithAnIssuingCA(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		withCA   bool
		wantCode codes.Code
	}{
		{name: "with a serviceAccounts block, issuance is served", withCA: true, wantCode: codes.OK},
		{name: "without one, it isn't", withCA: false, wantCode: codes.Unimplemented},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			env := servertest.NewEnv(t)
			issuers := servertest.NewIssuers(t)
			cfg := moduleConfig(t, env, issuers)
			if tt.withCA {
				certFile, keyFile := env.IssuingCAFiles(t)
				cfg.ServiceAccounts = &cpconfig.ServiceAccounts{CACert: certFile, CAKey: keyFile}
			}

			app := fxtest.New(t, moduleDeps(t, cfg, issuers), api.Module)
			app.RequireStart()
			t.Cleanup(app.RequireStop)

			csr, _ := identitytest.NewCSR(t)
			_, err := serviceaccounts.NewServiceAccountsServiceClient(servertest.Dial(t, cfg.Listener.Addr, env.ClientTLS(nil))).
				IssueCertificate(servertest.TokenContext(t, issuers.AccountAdmin(t)),
					serviceaccounts.IssueCertificateRequest_builder{Name: new("ci"), Csr: csr}.Build())

			require.Equal(t, tt.wantCode, status.Code(err), "err: %v", err)
		})
	}
}

// moduleConfig returns a config for api.Module serving on free local ports,
// with env's server certificate. The issuers' TLS certificates go in a CA
// file, the way the module trusts them, and their host (127.0.0.1) is an
// allowed private host, like an in-cluster identity provider. Dex is the
// shared test Dex.
func moduleConfig(t *testing.T, env *servertest.Env, issuers *servertest.Issuers) *cpconfig.Config {
	t.Helper()

	d := dextest.Config(t)
	return &cpconfig.Config{
		Listener: cpconfig.Listener{Addr: freeAddr(t), KeyFile: env.ServerKeyFile, CertFile: env.ServerCertFile},
		Health:   cpconfig.Listener{Addr: freeAddr(t)},
		OIDC:     cpconfig.OIDC{CAFile: issuers.CAFile(t), AllowedPrivateHosts: []string{"127.0.0.1"}},
		Dex: cpconfig.Dex{
			Issuer:            d.Issuer,
			GRPCAddr:          d.Addr,
			CAFile:            d.CAFile,
			CertFile:          d.CertFile,
			KeyFile:           d.KeyFile,
			IgnoredConnectors: d.IgnoredConnectors,
		},
	}
}

// moduleDeps supplies what api.Module needs from the rest of the app: cfg,
// a test logger, and a store on a new migrated database. The store holds
// issuers' providers: the platform issuer (admins are in the
// tmprl-platform-admins group) and one for a new account (admins are in
// tmprl-owners), the way the module reads them.
func moduleDeps(t *testing.T, cfg *cpconfig.Config, issuers *servertest.Issuers) fx.Option {
	t.Helper()

	s := storetest.NewStore(t)
	ctx := t.Context()
	_, err := s.Bootstrap(ctx, store.IdentityProviderSpec{
		Issuer:           issuers.Platform.URL,
		Audience:         servertest.Audience,
		RequireRoleClaim: true,
		RoleClaims:       []identity.RoleClaim{{Name: "groups", Value: "tmprl-platform-admins", Role: identity.RoleAdmin}},
	})
	require.NoError(t, err)
	acct, err := s.CreateAccount(ctx, "Acme")
	require.NoError(t, err)
	_, err = s.CreateIdentityProvider(ctx, acct.ID, store.IdentityProviderSpec{
		Issuer:     issuers.Acme.URL,
		Audience:   servertest.Audience,
		RoleClaims: []identity.RoleClaim{{Name: "groups", Value: "tmprl-owners", Role: identity.RoleAdmin}},
	})
	require.NoError(t, err)

	return fx.Options(
		fx.NopLogger,
		fx.Supply(cfg, s),
		fx.Provide(func() logr.Logger { return testr.New(t) }),
	)
}

// freeAddr returns a local address with a port that was free a moment ago.
func freeAddr(t *testing.T) string {
	t.Helper()

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := lis.Addr().String()
	require.NoError(t, lis.Close())

	return addr
}
