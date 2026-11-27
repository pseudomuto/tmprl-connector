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
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/dex"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/dex/dextest"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store/storetest"
	"github.com/pseudomuto/tmprl-connector/internal/identity"
	"github.com/pseudomuto/tmprl-connector/internal/identity/identitytest"
	"github.com/pseudomuto/tmprl-connector/internal/server/servertest"
)

// moduleUsers are tokens for the users moduleDeps sets up, as Dex would
// issue them.
type moduleUsers struct {
	// globalAdmin signs in through the platform's bootstrap connector.
	globalAdmin string

	// accountAdmin signs in through the new account's connector.
	accountAdmin string
}

func TestModuleServesTheAPIAndHealthChecks(t *testing.T) {
	t.Parallel()

	env := servertest.NewEnv(t)
	broker := servertest.NewBroker(t)
	cfg := moduleConfig(t, env, broker)

	deps, users := moduleDeps(t, cfg, broker)
	app := fxtest.New(t, deps, api.Module)
	app.RequireStart()
	t.Cleanup(app.RequireStop)

	client := accounts.NewAccountsServiceClient(servertest.Dial(t, cfg.Listener.Addr, env.ClientTLS(nil)))
	_, err := client.Create(servertest.TokenContext(t, users.globalAdmin), accounts.CreateRequest_builder{Name: new("Acme")}.Build())
	require.NoError(t, err)

	resp, err := http.Get("http://" + cfg.Health.Addr + "/readyz")
	require.NoError(t, err)
	_ = resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
}

func TestModuleAuthenticatesAgainstTheBroker(t *testing.T) {
	t.Parallel()

	env := servertest.NewEnv(t)
	broker := servertest.NewBroker(t)
	cfg := moduleConfig(t, env, broker)
	deps, users := moduleDeps(t, cfg, broker)
	app := fxtest.New(t, deps, api.Module)
	app.RequireStart()
	t.Cleanup(app.RequireStop)
	client := accounts.NewAccountsServiceClient(servertest.Dial(t, cfg.Listener.Addr, env.ClientTLS(nil)))
	stranger := identitytest.NewIssuer(t) // not the broker
	platformClient := dex.ClientID(identity.PlatformAccountID)
	admins := map[string]any{"sub": "op", "groups": []string{"tmprl-platform-admins"}}

	tests := []struct {
		name  string
		token string
		want  codes.Code
	}{
		{name: "a global admin of the platform's connector in Dex", token: users.globalAdmin, want: codes.OK},
		{
			// broker.Source registers it, but the module reads Dex.
			name:  "a token naming a connector Dex doesn't hold",
			token: broker.Mint(t, platformClient, servertest.PlatformConnectorID, admins),
			want:  codes.Unauthenticated,
		},
		{
			name: "a token from an issuer other than the broker",
			token: stranger.Mint(t, map[string]any{
				"aud":              platformClient,
				"sub":              "op",
				"groups":           []string{"tmprl-platform-admins"},
				"federated_claims": map[string]any{"connector_id": bootstrapConnectorID},
			}),
			want: codes.Unauthenticated,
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
		{name: "an allowlisted in-cluster broker is reachable", allowed: []string{"127.0.0.1"}, want: codes.OK},
		{name: "a broker on a private address isn't", want: codes.Unauthenticated},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			env := servertest.NewEnv(t)
			broker := servertest.NewBroker(t)
			cfg := moduleConfig(t, env, broker)
			cfg.OIDC.AllowedPrivateHosts = tt.allowed
			deps, users := moduleDeps(t, cfg, broker)
			app := fxtest.New(t, deps, api.Module)
			app.RequireStart()
			t.Cleanup(app.RequireStop)
			client := accounts.NewAccountsServiceClient(servertest.Dial(t, cfg.Listener.Addr, env.ClientTLS(nil)))

			_, err := client.Create(servertest.TokenContext(t, users.globalAdmin), accounts.CreateRequest_builder{Name: new("Acme")}.Build())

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

			broker := servertest.NewBroker(t)
			cfg := moduleConfig(t, servertest.NewEnv(t), broker)
			taken, err := net.Listen("tcp", tt.take(cfg))
			require.NoError(t, err)
			t.Cleanup(func() { _ = taken.Close() })

			deps, _ := moduleDeps(t, cfg, broker)
			app := fxtest.New(t, deps, api.Module)
			err = app.Start(t.Context())

			require.ErrorContains(t, err, tt.wantMsg)
			require.ErrorContains(t, err, tt.take(cfg))
		})
	}
}

func TestModuleStopsServingWhenTheAppStops(t *testing.T) {
	t.Parallel()

	broker := servertest.NewBroker(t)
	cfg := moduleConfig(t, servertest.NewEnv(t), broker)
	deps, _ := moduleDeps(t, cfg, broker)
	app := fxtest.New(t, deps, api.Module)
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
			broker := servertest.NewBroker(t)
			cfg := moduleConfig(t, env, broker)
			if tt.withCA {
				certFile, keyFile := env.IssuingCAFiles(t)
				cfg.ServiceAccounts = &cpconfig.ServiceAccounts{CACert: certFile, CAKey: keyFile}
			}

			deps, users := moduleDeps(t, cfg, broker)
			app := fxtest.New(t, deps, api.Module)
			app.RequireStart()
			t.Cleanup(app.RequireStop)

			csr, _ := identitytest.NewCSR(t)
			_, err := serviceaccounts.NewServiceAccountsServiceClient(servertest.Dial(t, cfg.Listener.Addr, env.ClientTLS(nil))).
				IssueCertificate(servertest.TokenContext(t, users.accountAdmin),
					serviceaccounts.IssueCertificateRequest_builder{Name: new("ci"), Csr: csr}.Build())

			require.Equal(t, tt.wantCode, status.Code(err), "err: %v", err)
		})
	}
}

// moduleConfig returns a config for api.Module serving on free local ports,
// with env's server certificate. broker plays Dex for tokens, so its URL is
// the dex block's issuer, while the dex block's API is the shared test
// Dex's. broker's TLS certificate goes in the OIDC CA file, the way the
// module trusts Dex, and its host (127.0.0.1) is an allowed private host,
// like an in-cluster Dex.
func moduleConfig(t *testing.T, env *servertest.Env, broker *servertest.Broker) *cpconfig.Config {
	t.Helper()

	d := dextest.Config(t)
	return &cpconfig.Config{
		Listener: cpconfig.Listener{Addr: freeAddr(t), KeyFile: env.ServerKeyFile, CertFile: env.ServerCertFile},
		Health:   cpconfig.Listener{Addr: freeAddr(t)},
		OIDC:     cpconfig.OIDC{CAFile: broker.CAFile(t), AllowedPrivateHosts: []string{"127.0.0.1"}},
		Dex: cpconfig.Dex{
			Issuer:            broker.Issuer(),
			GRPCAddr:          d.Addr,
			CAFile:            d.CAFile,
			CertFile:          d.CertFile,
			KeyFile:           d.KeyFile,
			IgnoredConnectors: d.IgnoredConnectors,
		},
	}
}

// moduleDeps supplies what api.Module needs from the rest of the app: cfg,
// a test logger, and a bootstrapped store on a new migrated database with
// a new account. It puts the platform's bootstrap connector and one for the
// account (admins are in the tmprl-owners group) in the shared Dex, where
// the module reads them, and returns tokens broker mints for their users.
func moduleDeps(t *testing.T, cfg *cpconfig.Config, broker *servertest.Broker) (fx.Option, moduleUsers) {
	t.Helper()

	s := storetest.NewStore(t)
	storetest.Bootstrap(t, s)
	acct, err := s.CreateAccount(t.Context(), "Acme")
	require.NoError(t, err)

	d := dextest.NewClient(t)
	putPlatformConnector(t, d)
	conn, err := d.CreateConnector(t.Context(), acct.ID, dex.ConnectorSpec{
		Name: "Acme SSO",
		OIDC: dex.OIDCConnector{Issuer: "https://idp.acme.example.com", ClientID: "tmprl-connector", ClientSecret: "s3cret"},
		RoleClaims: []identity.RoleClaim{
			{Name: "groups", Value: "tmprl-owners", Role: identity.RoleAdmin},
		},
	})
	require.NoError(t, err)

	users := moduleUsers{
		globalAdmin: bootstrapAdmin(t, broker),
		accountAdmin: broker.Mint(t, dex.ClientID(acct.ID), conn.ID,
			map[string]any{"sub": "owner", "groups": []string{"tmprl-owners"}}),
	}

	return fx.Options(
		fx.NopLogger,
		fx.Supply(cfg, s),
		fx.Provide(func() logr.Logger { return testr.New(t) }),
	), users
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
