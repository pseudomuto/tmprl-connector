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
	"github.com/pseudomuto/tmprl-connector/controlplane/api/sites/v1"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/api"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/dex"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/dex/dextest"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store/storetest"
	"github.com/pseudomuto/tmprl-connector/internal/identity"
	"github.com/pseudomuto/tmprl-connector/internal/identity/identitytest"
	"github.com/pseudomuto/tmprl-connector/internal/server/servertest"
)

// bootstrapConnectorID is the platform connector putPlatformConnector puts
// in Dex, at the ID controlplane bootstrap uses.
const bootstrapConnectorID = identity.PlatformAccountID + ".bootstrap"

// platformConnectorMu serializes putPlatformConnector.
var platformConnectorMu sync.Mutex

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
	broker := servertest.NewBroker(t)
	addr := startServer(t, withIssuance(t, env, config(t, env, broker)))

	assertion := identitytest.SignAssertion(t, *env.AccountClient(t), "https://localhost:9443", nil, nil)

	tests := []struct {
		name               string
		cert               bool
		token              string
		wantAccounts       codes.Code
		wantSites          codes.Code
		wantProviders      codes.Code
		wantAdminProviders codes.Code
	}{
		{
			name:               "an account user",
			token:              broker.AccountUser(t),
			wantAccounts:       codes.PermissionDenied,
			wantSites:          codes.PermissionDenied,
			wantProviders:      codes.PermissionDenied,
			wantAdminProviders: codes.PermissionDenied,
		},
		{
			name:               "an account admin",
			token:              broker.AccountAdmin(t),
			wantAccounts:       codes.PermissionDenied,
			wantSites:          codes.OK,
			wantProviders:      codes.OK,
			wantAdminProviders: codes.PermissionDenied,
		},
		{
			// A global admin is an admin of the platform account, so it
			// issues for, and manages the providers of, that account.
			name:               "a global admin",
			token:              broker.GlobalAdmin(t),
			wantAccounts:       codes.OK,
			wantSites:          codes.OK,
			wantProviders:      codes.OK,
			wantAdminProviders: codes.OK,
		},
		{
			name:               "neither a certificate nor a token",
			wantAccounts:       codes.Unauthenticated,
			wantSites:          codes.Unauthenticated,
			wantProviders:      codes.Unauthenticated,
			wantAdminProviders: codes.Unauthenticated,
		},
		{
			// The server never asks for it, so the certificate isn't even sent.
			name:               "a site's client certificate",
			cert:               true,
			wantAccounts:       codes.Unauthenticated,
			wantSites:          codes.Unauthenticated,
			wantProviders:      codes.Unauthenticated,
			wantAdminProviders: codes.Unauthenticated,
		},
		{
			name:               "a site assertion",
			token:              assertion,
			wantAccounts:       codes.Unauthenticated,
			wantSites:          codes.Unauthenticated,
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

			_, err = sites.NewSitesServiceClient(conn).ListSites(ctx, sites.ListSitesRequest_builder{}.Build())
			require.Equal(t, tt.wantSites, status.Code(err), "SitesService error: %v", err)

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
	broker := servertest.NewBroker(t)
	addr := startServer(t, withIssuance(t, env, config(t, env, broker)))

	// A data plane client would reject this pair; the control plane never
	// sees the certificate, so only the token counts.
	conn := servertest.Dial(t, addr, env.ClientTLS(env.AccountClient(t)))
	_, err := sites.NewSitesServiceClient(conn).ListSites(
		servertest.TokenContext(t, broker.AccountAdmin(t)), sites.ListSitesRequest_builder{}.Build())

	require.NoError(t, err)
}

func TestServerLogsTokenCallers(t *testing.T) {
	t.Parallel()

	env := servertest.NewEnv(t)
	broker := servertest.NewBroker(t)

	var (
		mu    sync.Mutex
		lines []string
	)
	cfg := withIssuance(t, env, config(t, env, broker))
	cfg.Logger = funcr.New(func(prefix, args string) {
		mu.Lock()
		defer mu.Unlock()
		lines = append(lines, args)
	}, funcr.Options{})
	addr := startServer(t, cfg)

	_, err := sites.NewSitesServiceClient(servertest.Dial(t, addr, env.ClientTLS(nil))).ListSites(
		servertest.TokenContext(t, broker.AccountAdmin(t)), sites.ListSitesRequest_builder{}.Build())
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
				!strings.Contains(line, "sites.v1.SitesService") {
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
	cfg := config(t, env, servertest.NewBroker(t))
	cfg.Store = storetest.NewStore(t) // migrated, but never bootstrapped

	srv, err := api.NewServer(cfg)

	require.Nil(t, srv)
	require.ErrorIs(t, err, store.ErrNotBootstrapped)
	require.Equal(t, 1, strings.Count(err.Error(), "run `controlplane bootstrap`"), "error: %v", err)
}

func TestNewServerRequiresThePlatformsClientInDex(t *testing.T) {
	t.Parallel()

	env := servertest.NewEnv(t)
	cfg := config(t, env, servertest.NewBroker(t))
	cfg.Dex = dialDex(t, dextest.Isolated(t)) // holds no client at all

	srv, err := api.NewServer(cfg)

	require.Nil(t, srv)
	require.ErrorContains(t, err, "the platform account has no identity provider in Dex; run controlplane bootstrap")
}

func TestServerRejectsADeletedAccountsUsers(t *testing.T) {
	t.Parallel()

	env := servertest.NewEnv(t)
	broker := servertest.NewBroker(t)
	cfg := config(t, env, broker)
	cfg.Broker = nil // read the registrations from Dex
	cfg.Dex = isolatedDex(t)
	cfg.TrustReloadInterval = 20 * time.Millisecond
	addr := startServer(t, cfg)
	conn := servertest.Dial(t, addr, env.ClientTLS(nil))
	admin := identityadmin.NewIdentityAdminServiceClient(conn)
	adminCtx := servertest.TokenContext(t, bootstrapAdmin(t, broker))

	created, err := admin.CreateProvider(adminCtx, identityadmin.CreateProviderRequest_builder{
		AccountId: new(acmeAccountID), Spec: providerSpec("https://idp.acme.example.com"),
	}.Build())
	require.NoError(t, err)
	listOwn := func() error {
		ctx := servertest.TokenContext(t, acmeOwner(t, broker, created.GetProvider().GetId()))
		_, err := identityv1.NewIdentityServiceClient(conn).ListProviders(ctx, identityv1.ListProvidersRequest_builder{}.Build())
		return err
	}
	require.NoError(t, listOwn(), "acme's admin signs in before the account is deleted")

	_, err = accounts.NewAccountsServiceClient(conn).Delete(adminCtx, accounts.DeleteRequest_builder{Id: new(acmeAccountID)}.Build())
	require.NoError(t, err)

	t.Run("its users are unauthenticated once the providers reload", func(t *testing.T) {
		require.Eventually(t, func() bool {
			return status.Code(listOwn()) == codes.Unauthenticated
		}, 2*time.Second, 20*time.Millisecond)
	})

	t.Run("a global admin still reads its providers", func(t *testing.T) {
		listed, err := admin.ListProviders(adminCtx, identityadmin.ListProvidersRequest_builder{AccountId: new(acmeAccountID)}.Build())
		require.NoError(t, err)
		require.Len(t, listed.GetProviders(), 1)
	})
}

func TestNewServerRejectsBadConfig(t *testing.T) {
	t.Parallel()

	env := servertest.NewEnv(t)
	broker := servertest.NewBroker(t)
	notADenylist := filepath.Join(t.TempDir(), "denied.txt")
	require.NoError(t, os.WriteFile(notADenylist, []byte("not a fingerprint\n"), 0o600))

	tests := []struct {
		name    string
		cfg     func(api.Config) api.Config
		wantErr string
	}{
		{
			name: "no broker issuer",
			cfg: func(c api.Config) api.Config {
				c.BrokerIssuer = ""
				return c
			},
			wantErr: "a broker issuer is required",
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
			name: "no site workflows",
			cfg: func(c api.Config) api.Config {
				c.SiteWorkflows = nil
				return c
			},
			wantErr: "site workflows are required",
		},
		{
			name: "no task registry",
			cfg: func(c api.Config) api.Config {
				c.Tasks = nil
				return c
			},
			wantErr: "a task registry is required",
		},
		{
			name: "no task workflows",
			cfg: func(c api.Config) api.Config {
				c.TaskWorkflows = nil
				return c
			},
			wantErr: "task workflows are required",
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
			name: "a broker keys URL without a host",
			cfg: func(c api.Config) api.Config {
				c.OIDCHTTPClient = nil
				c.BrokerKeysURL = "https:///keys"
				return c
			},
			wantErr: "has no host",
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
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			srv, err := api.NewServer(tt.cfg(config(t, env, broker)))

			require.Nil(t, srv)
			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}

// config returns a control plane config using env's server certificate,
// broker as the Dex issuer and its registrations, a bootstrapped store on a
// new migrated database that has the account broker's acme tokens belong
// to, and a client for the shared Dex, which holds the platform's bootstrap
// connector.
func config(t *testing.T, env *servertest.Env, broker *servertest.Broker) api.Config {
	t.Helper()

	cfg, _ := configWithDatabase(t, env, broker)

	return cfg
}

// configWithDatabase is config, also returning its database's URL, for tests
// that write rows the store wouldn't.
func configWithDatabase(t *testing.T, env *servertest.Env, broker *servertest.Broker) (api.Config, string) {
	t.Helper()

	databaseURL := storetest.NewDatabase(t)
	s := storetest.OpenStore(t, databaseURL)
	_, err := s.Migrate(t.Context())
	require.NoError(t, err)
	storetest.Bootstrap(t, s)
	storetest.CreateAccount(t, databaseURL, acmeAccountID, "Acme")

	d := dextest.NewClient(t)
	putPlatformConnector(t, d)

	return api.Config{
		Store:           s,
		Dex:             d,
		CertFile:        env.ServerCertFile,
		KeyFile:         env.ServerKeyFile,
		BrokerIssuer:    broker.Issuer(),
		Broker:          broker.Source(),
		OIDCHTTPClient:  broker.HTTPClient(),
		Logger:          testr.New(t),
		ShutdownTimeout: 5 * time.Second,
		SiteWorkflows:   &fakeSiteWorkflows{},
		Tasks:           testRegistry(t),
		TaskWorkflows:   &fakeTaskWorkflows{},
	}, databaseURL
}

// putPlatformConnector puts the platform's bootstrap connector in d, the
// way controlplane bootstrap does, so a server can start against it. Its
// admins are in the tmprl-platform-admins group (see bootstrapAdmin).
// Calls are serialized: they all write the same connector and the
// platform's client, and Dex's API can't create-or-replace atomically.
func putPlatformConnector(t *testing.T, d *dex.Client) {
	t.Helper()

	platformConnectorMu.Lock()
	defer platformConnectorMu.Unlock()

	_, err := d.PutConnector(t.Context(), bootstrapConnectorID, dex.ConnectorSpec{
		Name: "Platform SSO",
		OIDC: dex.OIDCConnector{
			Issuer:       "https://idp.platform.example.com",
			ClientID:     "tmprl-connector",
			ClientSecret: "s3cret",
		},
		RequireRoleClaim: true,
		RoleClaims: []identity.RoleClaim{
			{Name: "groups", Value: "tmprl-platform-admins", Role: identity.RoleAdmin},
		},
	})
	require.NoError(t, err)
}

// bootstrapAdmin mints a global admin's token as Dex would issue it for
// the platform's bootstrap connector, for a server that reads its
// registrations from Dex rather than from broker.Source.
func bootstrapAdmin(t *testing.T, broker *servertest.Broker) string {
	t.Helper()

	return broker.Mint(t, dex.ClientID(identity.PlatformAccountID), bootstrapConnectorID,
		map[string]any{"sub": "op", "groups": []string{"tmprl-platform-admins"}})
}

// acmeOwner mints a token as Dex would issue it to an acmeco user in the
// owners group who signed in through connectorID, which providerSpec makes
// an account admin.
func acmeOwner(t *testing.T, broker *servertest.Broker, connectorID string) string {
	t.Helper()

	return broker.Mint(t, dex.ClientID(acmeAccountID), connectorID,
		map[string]any{"sub": "owner", "groups": []string{"owners"}})
}

// withIssuance returns cfg with env's issuing CA configured for issuing site
// certificates.
func withIssuance(t *testing.T, env *servertest.Env, cfg api.Config) api.Config {
	t.Helper()

	cfg.SiteCACertFile, cfg.SiteCAKeyFile = env.IssuingCAFiles(t)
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
