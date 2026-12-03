package api_test

import (
	"encoding/json"
	"encoding/pem"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/go-logr/logr"
	"github.com/go-logr/logr/testr"
	"github.com/stretchr/testify/require"
	"go.uber.org/fx"
	"go.uber.org/fx/fxtest"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/pseudomuto/tmprl-connector/controlplane/api/accounts/v1"
	identityv1 "github.com/pseudomuto/tmprl-connector/controlplane/api/identity/v1"
	"github.com/pseudomuto/tmprl-connector/controlplane/api/sites/v1"
	"github.com/pseudomuto/tmprl-connector/controlplane/api/taskadmin/v1"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/api"
	cpconfig "github.com/pseudomuto/tmprl-connector/controlplane/internal/config"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/dex"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/dex/dextest"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store/storetest"
	"github.com/pseudomuto/tmprl-connector/internal/identity"
	"github.com/pseudomuto/tmprl-connector/internal/identity/identitytest"
	"github.com/pseudomuto/tmprl-connector/internal/server/servertest"
	"github.com/pseudomuto/tmprl-connector/internal/temporal"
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

func TestModuleServesTheAuthListener(t *testing.T) {
	t.Parallel()

	env := servertest.NewEnv(t)
	broker := servertest.NewBroker(t)
	cfg := moduleConfig(t, env, broker)
	deps, _ := moduleDeps(t, cfg, broker)
	app := fxtest.New(t, deps, api.Module)
	app.RequireStart()
	t.Cleanup(app.RequireStop)
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: env.ClientTLS(nil)}}
	t.Cleanup(client.CloseIdleConnections)

	t.Run("the auth listener serves the discovery document", func(t *testing.T) {
		t.Parallel()

		resp, err := client.Get("https://" + cfg.Auth.Listener.Addr + "/.well-known/tmprl-configuration")
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		require.Equal(t, http.StatusOK, resp.StatusCode)

		var doc map[string]string
		require.NoError(t, json.NewDecoder(resp.Body).Decode(&doc))
		require.Equal(t, map[string]string{"issuer": cfg.Dex.Issuer, "grpcAddress": cfg.Auth.GRPCAddress}, doc)
	})

	t.Run("the auth listener proxies login paths to Dex over a trusted connection", func(t *testing.T) {
		t.Parallel()

		resp, err := client.Get("https://" + cfg.Auth.Listener.Addr + "/auth/.well-known/openid-configuration")
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)

		require.Equal(t, http.StatusOK, resp.StatusCode)
		require.Equal(t, "dex discovery", string(body))
	})

	t.Run("the auth listener doesn't serve the gRPC API's paths", func(t *testing.T) {
		t.Parallel()

		resp, err := client.Get("https://" + cfg.Auth.Listener.Addr + "/accounts.v1.AccountsService/Create")
		require.NoError(t, err)
		_ = resp.Body.Close()

		require.Equal(t, http.StatusNotFound, resp.StatusCode)
	})
}

func TestModuleServesTheConfiguredAuthCertificate(t *testing.T) {
	t.Parallel()

	env := servertest.NewEnv(t)
	authEnv := servertest.NewEnv(t)
	broker := servertest.NewBroker(t)
	cfg := moduleConfig(t, env, broker)
	cfg.Auth.Listener.KeyFile = authEnv.ServerKeyFile
	cfg.Auth.Listener.CertFile = authEnv.ServerCertFile
	deps, _ := moduleDeps(t, cfg, broker)
	app := fxtest.New(t, deps, api.Module)
	app.RequireStart()
	t.Cleanup(app.RequireStop)

	// Trusting only authEnv's CA proves the chain too, but the peer
	// certificate is compared so it can't pass by a shared CA.
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: authEnv.ClientTLS(nil)}}
	t.Cleanup(client.CloseIdleConnections)

	resp, err := client.Get("https://" + cfg.Auth.Listener.Addr + "/.well-known/tmprl-configuration")
	require.NoError(t, err)
	_ = resp.Body.Close()

	pemBytes, err := os.ReadFile(authEnv.ServerCertFile)
	require.NoError(t, err)
	block, _ := pem.Decode(pemBytes)
	require.NotNil(t, block)
	require.Equal(t, block.Bytes, resp.TLS.PeerCertificates[0].Raw)

	apiPEM, err := os.ReadFile(env.ServerCertFile)
	require.NoError(t, err)
	apiBlock, _ := pem.Decode(apiPEM)
	require.NotNil(t, apiBlock)
	require.NotEqual(t, apiBlock.Bytes, resp.TLS.PeerCertificates[0].Raw, "the API listener's certificate was served")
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

func TestModuleAllowsDexWebHostOnlyForKeys(t *testing.T) {
	t.Parallel()

	// dex.webUrl's host is 127.0.0.1, and nothing is listed in
	// oidc.allowedPrivateHosts.
	env := servertest.NewEnv(t)
	broker := servertest.NewBroker(t)
	cfg := moduleConfig(t, env, broker)
	cfg.OIDC.AllowedPrivateHosts = nil
	deps, users := moduleDeps(t, cfg, broker)
	app := fxtest.New(t, deps, api.Module)
	app.RequireStart()
	t.Cleanup(app.RequireStop)
	conn := servertest.Dial(t, cfg.Listener.Addr, env.ClientTLS(nil))

	t.Run("tokens verify with keys from dex.webUrl's unlisted private host", func(t *testing.T) {
		t.Parallel()

		_, err := accounts.NewAccountsServiceClient(conn).Create(
			servertest.TokenContext(t, users.globalAdmin), accounts.CreateRequest_builder{Name: new("Acme")}.Build())

		require.NoError(t, err)
	})

	t.Run("a connector issuer on dex.webUrl's host is still refused", func(t *testing.T) {
		t.Parallel()

		_, err := identityv1.NewIdentityServiceClient(conn).CreateProvider(
			servertest.TokenContext(t, users.accountAdmin),
			identityv1.CreateProviderRequest_builder{Spec: providerSpec("https://127.0.0.1:8443")}.Build())

		require.Equal(t, codes.InvalidArgument, status.Code(err), "err: %v", err)
		require.Equal(t, "issuer can't be this service's own identity broker", status.Convert(err).Message())
	})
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
		{
			name:    "the auth port",
			take:    func(c *cpconfig.Config) string { return c.Auth.Listener.Addr },
			wantMsg: "listening for logins on",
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

func TestModuleServesTheConfiguredTaskKinds(t *testing.T) {
	t.Parallel()

	env := servertest.NewEnv(t)
	broker := servertest.NewBroker(t)
	cfg := moduleConfig(t, env, broker)
	cfg.Tasks.Images = map[string]string{"noop": noopImage}

	deps, users := moduleDeps(t, cfg, broker)
	app := fxtest.New(t, deps, api.Module)
	app.RequireStart()
	t.Cleanup(app.RequireStop)

	resp, err := taskadmin.NewTaskAdminServiceClient(servertest.Dial(t, cfg.Listener.Addr, env.ClientTLS(nil))).
		ListTaskKinds(servertest.TokenContext(t, users.globalAdmin), taskadmin.ListTaskKindsRequest_builder{}.Build())
	require.NoError(t, err)
	require.Len(t, resp.GetKinds(), 1)
	require.Equal(t, noopImage, resp.GetKinds()[0].GetImage())
}

func TestModuleFailsToStartWithAnUnknownTaskKind(t *testing.T) {
	t.Parallel()

	broker := servertest.NewBroker(t)
	cfg := moduleConfig(t, servertest.NewEnv(t), broker)
	cfg.Tasks.Images = map[string]string{"nope": noopImage}

	deps, _ := moduleDeps(t, cfg, broker)
	app := fx.New(deps, api.Module)

	require.ErrorContains(t, app.Err(), `task kind "nope"`)
}

func TestModuleStopsServingWhenTheAppStops(t *testing.T) {
	t.Parallel()

	broker := servertest.NewBroker(t)
	cfg := moduleConfig(t, servertest.NewEnv(t), broker)
	deps, _ := moduleDeps(t, cfg, broker)
	app := fxtest.New(t, deps, api.Module)
	app.RequireStart()
	app.RequireStop()

	for _, addr := range []string{cfg.Listener.Addr, cfg.Health.Addr, cfg.Auth.Listener.Addr} {
		conn, err := net.Dial("tcp", addr)
		if err == nil {
			_ = conn.Close()
		}
		require.Error(t, err, "%s still accepts connections after the app stopped", addr)
	}
}

func TestModuleServesSitesOnlyWithAnIssuingCA(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		withCA   bool
		wantCode codes.Code
	}{
		{name: "with an issuingCA block, sites are served", withCA: true, wantCode: codes.OK},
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
				cfg.IssuingCA = &cpconfig.IssuingCA{CACert: certFile, CAKey: keyFile}
			}

			deps, users := moduleDeps(t, cfg, broker)
			app := fxtest.New(t, deps, api.Module)
			app.RequireStart()
			t.Cleanup(app.RequireStop)

			_, err := sites.NewSitesServiceClient(servertest.Dial(t, cfg.Listener.Addr, env.ClientTLS(nil))).
				ListSites(servertest.TokenContext(t, users.accountAdmin), sites.ListSitesRequest_builder{}.Build())

			require.Equal(t, tt.wantCode, status.Code(err), "err: %v", err)
		})
	}
}

// dexWeb is the stand-in for Dex's web endpoint.
type dexWeb struct {
	// url is the endpoint with Dex's issuer path, like dex.webUrl.
	url string

	// caFile trusts both the endpoint and the broker.
	caFile string
}

// fakeDexWeb starts a TLS server playing Dex's in-cluster web endpoint, which
// serves what the module needs of it under /auth: the signing keys (broker's)
// and a discovery document. The module fetches keys from dex.webUrl + /keys,
// so the broker, whose keys are at its root, can't be the web endpoint
// itself.
func fakeDexWeb(t *testing.T, broker *servertest.Broker) dexWeb {
	t.Helper()

	mux := http.NewServeMux()
	mux.HandleFunc("GET /auth/keys", func(w http.ResponseWriter, _ *http.Request) {
		resp, err := broker.HTTPClient().Get(broker.Issuer() + "/keys")
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer func() { _ = resp.Body.Close() }()
		_, _ = io.Copy(w, resp.Body)
	})
	mux.HandleFunc("GET /auth/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("dex discovery"))
	})
	srv := httptest.NewTLSServer(mux)
	t.Cleanup(srv.Close)

	// The module trusts one CA file for the broker and for Dex's web
	// endpoint, so it holds both certificates.
	brokerCA, err := os.ReadFile(broker.CAFile(t))
	require.NoError(t, err)
	webCA := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	caFile := filepath.Join(t.TempDir(), "oidc-ca.pem")
	require.NoError(t, os.WriteFile(caFile, append(brokerCA, webCA...), 0o600))

	return dexWeb{url: srv.URL + "/auth", caFile: caFile}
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
	web := fakeDexWeb(t, broker)
	return &cpconfig.Config{
		Listener: cpconfig.Listener{Addr: freeAddr(t), KeyFile: env.ServerKeyFile, CertFile: env.ServerCertFile},
		Health:   cpconfig.Listener{Addr: freeAddr(t)},
		Auth: cpconfig.Auth{
			// No key or cert: it serves the API listener's pair.
			Listener:    cpconfig.Listener{Addr: freeAddr(t)},
			PublicURL:   "https://cp.example.com",
			GRPCAddress: "cp.example.com:443",
		},
		OIDC: cpconfig.OIDC{CAFile: web.caFile, AllowedPrivateHosts: []string{"127.0.0.1"}},
		// The client is lazy, so nothing needs to listen here.
		Temporal: temporal.Config{HostPort: "127.0.0.1:7233", Namespace: "tmprl"},
		Dex: cpconfig.Dex{
			Issuer:            broker.Issuer(),
			WebURL:            web.url,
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
